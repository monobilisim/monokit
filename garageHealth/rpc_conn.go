//go:build linux

package garageHealth

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"
)

const tcpStateEstablished = "01"

func CountRPCEstablished(port int, warnThreshold int) RPCConnStatus {
	return countRPCEstablishedFromFiles(port, warnThreshold, "/proc/net/tcp", "/proc/net/tcp6")
}

func countRPCEstablishedFromFiles(port int, warnThreshold int, files ...string) RPCConnStatus {
	status := RPCConnStatus{
		Port:          port,
		WarnThreshold: warnThreshold,
	}
	if port <= 0 {
		port = defaultRPCPort
		status.Port = port
	}

	total := 0
	anyRead := false
	var lastErr error
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			lastErr = err
			continue
		}
		anyRead = true
		n, err := parseProcNetTCP(f, port)
		f.Close()
		if err != nil {
			lastErr = err
			continue
		}
		total += n
	}

	if !anyRead && lastErr != nil {
		status.Error = lastErr.Error()
		return status
	}

	status.Established = total
	if warnThreshold > 0 && total >= warnThreshold {
		status.Exceeded = true
	}
	return status
}

func parseProcNetTCP(r io.Reader, targetPort int) (int, error) {
	scanner := bufio.NewScanner(r)
	count := 0
	firstLine := true
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if firstLine {
			firstLine = false
			if strings.HasPrefix(line, "sl") {
				continue
			}
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if fields[3] != tcpStateEstablished {
			continue
		}
		localPort, ok1 := parseProcHexPort(fields[1])
		remotePort, ok2 := parseProcHexPort(fields[2])
		if (ok1 && localPort == targetPort) || (ok2 && remotePort == targetPort) {
			count++
		}
	}
	return count, scanner.Err()
}

func parseProcHexPort(addr string) (int, bool) {
	idx := strings.LastIndexByte(addr, ':')
	if idx < 0 || idx+1 >= len(addr) {
		return 0, false
	}
	v, err := strconv.ParseInt(addr[idx+1:], 16, 32)
	if err != nil {
		return 0, false
	}
	return int(v), true
}
