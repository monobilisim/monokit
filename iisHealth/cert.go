package iisHealth

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxParallelCertChecks = 8

// certTarget is one HTTPS endpoint to check and the sites bound to it.
type certTarget struct {
	Endpoint   string
	Address    string
	ServerName string
	Sites      []string
}

// certTargets lists the HTTPS endpoints of the given sites. The certificate
// is read the way a client gets it: over TLS from the binding's address, or
// from this host when the binding is on all addresses, with the binding's
// host name as SNI so a host-specific certificate is the one returned.
func certTargets(sites []Site) []certTarget {
	byKey := make(map[string]*certTarget)
	var order []string
	for _, s := range sites {
		for _, b := range s.Bindings {
			if !strings.EqualFold(b.Protocol, "https") {
				continue
			}
			ip, port, host, ok := splitBinding(b.Information)
			if !ok {
				continue
			}

			dialIP := strings.Trim(ip, "[]")
			if dialIP == "" || dialIP == "*" {
				dialIP = "127.0.0.1"
			}
			serverName := ""
			if host != "" && !strings.Contains(host, "*") {
				serverName = host
			}
			label := host
			if label == "" {
				label = ip
				if label == "" {
					label = "*"
				}
			}

			t := certTarget{
				Endpoint:   "https://" + label + ":" + port,
				Address:    net.JoinHostPort(dialIP, port),
				ServerName: serverName,
			}
			key := t.Address + "|" + t.ServerName
			if existing, ok := byKey[key]; ok {
				if !slices.Contains(existing.Sites, s.Name) {
					existing.Sites = append(existing.Sites, s.Name)
				}
				continue
			}
			t.Sites = []string{s.Name}
			byKey[key] = &t
			order = append(order, key)
		}
	}

	targets := make([]certTarget, 0, len(order))
	for _, k := range order {
		targets = append(targets, *byKey[k])
	}
	sort.SliceStable(targets, func(i, j int) bool { return targets[i].Endpoint < targets[j].Endpoint })
	return targets
}

// fetchCertificate returns the leaf certificate served at address. It only
// reads the certificate, so the chain is not verified: an expiring
// self-signed or internal certificate must still be reported.
func fetchCertificate(address, serverName string, timeout time.Duration) (*x509.Certificate, error) {
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", address, &tls.Config{
		ServerName:         serverName,
		InsecureSkipVerify: true, //nolint:gosec // only the expiry is read
		MinVersion:         tls.VersionTLS10,
	})
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return nil, errors.New("no certificate was presented")
	}
	return certs[0], nil
}

// checkCertificates reads the certificate of each target and rates its
// expiry against expiryDays.
func checkCertificates(targets []certTarget, expiryDays int, timeout time.Duration, now time.Time) []CertInfo {
	results := make([]CertInfo, len(targets))
	sem := make(chan struct{}, maxParallelCertChecks)
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(i int, t certTarget) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			info := CertInfo{Endpoint: t.Endpoint, Address: t.Address, ServerName: t.ServerName, Sites: t.Sites}
			cert, err := fetchCertificate(t.Address, t.ServerName, timeout)
			if err != nil {
				info.Status = CertError
				info.Problem = describeTLSError(err)
			} else {
				rateCertificate(&info, cert, expiryDays, now)
			}
			results[i] = info
		}(i, t)
	}
	wg.Wait()
	return results
}

// describeTLSError words a failed certificate read without the local port,
// which changes on every run. HTTP.sys answers the TLS handshake by closing
// the connection when no certificate is bound to the address and port.
func describeTLSError(err error) string {
	msg := err.Error()
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		msg = opErr.Op + ": " + opErr.Err.Error()
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "forcibly closed") || strings.Contains(lower, "connection reset") || strings.HasSuffix(lower, ": eof") {
		msg += " (the connection was closed during the TLS handshake: is a certificate bound to this address and port? See netsh http show sslcert)"
	}
	return msg
}

func rateCertificate(info *CertInfo, cert *x509.Certificate, expiryDays int, now time.Time) {
	notAfter := cert.NotAfter
	info.NotAfter = &notAfter
	info.Subject = cert.Subject.String()
	info.Issuer = cert.Issuer.String()

	left := notAfter.Sub(now)
	days := int(left / (24 * time.Hour))
	info.DaysLeft = &days
	switch {
	case left <= 0:
		info.Status = CertExpired
	case days < expiryDays:
		info.Status = CertExpiring
	default:
		info.Status = CertValid
	}
}
