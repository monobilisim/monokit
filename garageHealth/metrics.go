//go:build linux

package garageHealth

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

func (c *AdminClient) FetchMetrics(ctx context.Context) (*PrometheusMetrics, error) {
	if c.metricsToken == "" {
		return &PrometheusMetrics{Available: false}, nil
	}

	body, status, err := c.doRequest(ctx, http.MethodGet, "/metrics", nil, c.metricsToken)
	if err != nil {
		return &PrometheusMetrics{Available: false, Error: err.Error()}, err
	}
	if status == http.StatusForbidden || status == http.StatusUnauthorized || status == http.StatusNotFound {
		return &PrometheusMetrics{Available: false}, nil
	}
	if status != http.StatusOK {
		err := fmt.Errorf("/metrics returned HTTP %d", status)
		return &PrometheusMetrics{Available: false, Error: err.Error()}, err
	}

	return parsePrometheusMetrics(body), nil
}

func parsePrometheusMetrics(body []byte) *PrometheusMetrics {
	out := &PrometheusMetrics{Available: true}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, val, ok := parsePromLine(line)
		if !ok {
			continue
		}
		switch name {
		case "block_corruption_counter":
			out.BlockCorruptionCounter += val
		case "block_ram_buffer_free_kb":
			out.BlockRAMBufferFreeKB = val
			out.HasRAMBufferMetric = true
		}
	}
	return out
}

func parsePromLine(line string) (string, float64, bool) {
	var name, rest string
	if idx := strings.IndexByte(line, '{'); idx >= 0 {
		name = strings.TrimSpace(line[:idx])
		end := strings.IndexByte(line[idx:], '}')
		if end < 0 {
			return "", 0, false
		}
		rest = strings.TrimSpace(line[idx+end+1:])
	} else {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return "", 0, false
		}
		name = fields[0]
		rest = fields[1]
	}

	valFields := strings.Fields(rest)
	if len(valFields) == 0 {
		return "", 0, false
	}
	val, err := strconv.ParseFloat(valFields[0], 64)
	if err != nil {
		return "", 0, false
	}
	return name, val, true
}
