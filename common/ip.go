package common

import "net"

// OutboundIP returns the local address this host uses for outgoing traffic.
// Dialing UDP sends no packets; it only picks the route.
func OutboundIP() string {
	conn, err := net.Dial("udp", "1.1.1.1:80")
	if err != nil {
		return ""
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}
