package iisHealth

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// IIS is read with appcmd.exe, which ships with the Web Server role itself:
// the IISAdministration/WebAdministration modules and the WMI provider need
// optional features. Its XML output is UTF-8 whatever the console code page.

const appcmdTimeout = 30 * time.Second

func appcmdPath() string {
	windir := os.Getenv("windir")
	if windir == "" {
		windir = `C:\Windows`
	}
	return filepath.Join(windir, "System32", "inetsrv", "appcmd.exe")
}

// commandRunner runs a program and returns its standard output. It is a
// variable so tests can replace it.
var commandRunner = func(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), appcmdTimeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && len(out) == 0 && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, err
}

// runAppcmd runs appcmd with args and checks its output is appcmd XML.
// appcmd exits with 1 when a list is empty, so the output decides success.
func runAppcmd(args ...string) ([]byte, error) {
	out, err := commandRunner(appcmdPath(), args...)
	if bytes.Contains(out, []byte("<appcmd")) {
		return out, nil
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return nil, fmt.Errorf("appcmd %s: %s", strings.Join(args, " "), msg)
	}
	if err != nil {
		return nil, fmt.Errorf("appcmd %s: %w", strings.Join(args, " "), err)
	}
	return nil, fmt.Errorf("appcmd %s: no output", strings.Join(args, " "))
}

type appcmdSiteList struct {
	Sites []struct {
		Name   string `xml:"SITE.NAME,attr"`
		ID     string `xml:"SITE.ID,attr"`
		State  string `xml:"state,attr"`
		Config struct {
			ServerAutoStart string `xml:"serverAutoStart,attr"`
			Bindings        []struct {
				Protocol    string `xml:"protocol,attr"`
				Information string `xml:"bindingInformation,attr"`
				SslFlags    string `xml:"sslFlags,attr"`
			} `xml:"bindings>binding"`
		} `xml:"site"`
	} `xml:"SITE"`
}

type appcmdPoolList struct {
	Pools []struct {
		Name     string `xml:"APPPOOL.NAME,attr"`
		State    string `xml:"state,attr"`
		Runtime  string `xml:"RuntimeVersion,attr"`
		Pipeline string `xml:"PipelineMode,attr"`
		Config   struct {
			AutoStart string `xml:"autoStart,attr"`
		} `xml:"add"`
	} `xml:"APPPOOL"`
}

type appcmdAppList struct {
	Apps []struct {
		Name string `xml:"APP.NAME,attr"`
		Pool string `xml:"APPPOOL.NAME,attr"`
	} `xml:"APP"`
}

// attrTrue reads a boolean attribute whose IIS default is true.
func attrTrue(v string) bool {
	return !strings.EqualFold(strings.TrimSpace(v), "false")
}

// parseSites parses "appcmd list site /config:* /xml". The result is never
// nil, even without sites.
func parseSites(data []byte) ([]Site, error) {
	var list appcmdSiteList
	if err := xml.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("parse appcmd site list: %w", err)
	}
	sites := make([]Site, 0, len(list.Sites))
	for _, s := range list.Sites {
		site := Site{
			Name:            s.Name,
			ID:              s.ID,
			State:           s.State,
			ServerAutoStart: attrTrue(s.Config.ServerAutoStart),
		}
		for _, b := range s.Config.Bindings {
			flags, _ := strconv.Atoi(b.SslFlags)
			site.Bindings = append(site.Bindings, Binding{Protocol: b.Protocol, Information: b.Information, SslFlags: flags})
		}
		sites = append(sites, site)
	}
	return sites, nil
}

// parseAppPools parses "appcmd list apppool /config:* /xml". The result is
// never nil, even without pools.
func parseAppPools(data []byte) ([]AppPool, error) {
	var list appcmdPoolList
	if err := xml.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("parse appcmd apppool list: %w", err)
	}
	pools := make([]AppPool, 0, len(list.Pools))
	for _, p := range list.Pools {
		pools = append(pools, AppPool{
			Name:      p.Name,
			State:     p.State,
			Runtime:   p.Runtime,
			Pipeline:  p.Pipeline,
			AutoStart: attrTrue(p.Config.AutoStart),
		})
	}
	return pools, nil
}

// parseApps parses "appcmd list app /xml" into the applications of each pool.
// Pool names are compared without case, as IIS does.
func parseApps(data []byte) (map[string][]string, error) {
	var list appcmdAppList
	if err := xml.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("parse appcmd app list: %w", err)
	}
	apps := make(map[string][]string)
	for _, a := range list.Apps {
		key := strings.ToLower(a.Pool)
		apps[key] = append(apps[key], a.Name)
	}
	for _, names := range apps {
		sort.Strings(names)
	}
	return apps, nil
}

// readIIS reads the sites, the application pools and the applications each
// pool serves.
func readIIS() ([]Site, []AppPool, error) {
	out, err := runAppcmd("list", "site", "/config:*", "/xml")
	if err != nil {
		return nil, nil, err
	}
	sites, err := parseSites(out)
	if err != nil {
		return nil, nil, err
	}

	out, err = runAppcmd("list", "apppool", "/config:*", "/xml")
	if err != nil {
		return nil, nil, err
	}
	pools, err := parseAppPools(out)
	if err != nil {
		return nil, nil, err
	}

	out, err = runAppcmd("list", "app", "/xml")
	if err != nil {
		return nil, nil, err
	}
	apps, err := parseApps(out)
	if err != nil {
		return nil, nil, err
	}
	for i := range pools {
		pools[i].Apps = apps[strings.ToLower(pools[i].Name)]
	}
	return sites, pools, nil
}

// splitBinding splits IIS's "ip:port:host" binding information. The address
// is "*" for all unassigned addresses and an IPv6 address is in brackets.
func splitBinding(info string) (ip, port, host string, ok bool) {
	i := strings.LastIndex(info, ":")
	if i < 0 {
		return "", "", "", false
	}
	host = info[i+1:]
	rest := info[:i]
	j := strings.LastIndex(rest, ":")
	if j < 0 {
		return "", "", "", false
	}
	ip, port = rest[:j], rest[j+1:]
	if _, err := strconv.Atoi(port); err != nil {
		return "", "", "", false
	}
	return ip, port, host, true
}
