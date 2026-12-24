package iisHealth

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// WAS logs why it stopped an application pool (rapid-fail protection, an
// invalid identity, a crashing worker process) to the System log, with the
// pool's name in the AppPoolID field.

const (
	wasProvider     = "Microsoft-Windows-WAS"
	wasEventMaxAge  = 24 * time.Hour
	wasEventLimit   = 200
	maxEventMessage = 400
)

func wevtutilPath() string {
	windir := os.Getenv("windir")
	if windir == "" {
		windir = `C:\Windows`
	}
	return filepath.Join(windir, "System32", "wevtutil.exe")
}

// latestWASEvents returns the newest WAS event of the last day for each pool,
// keyed by the lower-cased pool name.
func latestWASEvents() (map[string]Event, error) {
	query := fmt.Sprintf("*[System[Provider[@Name='%s'] and TimeCreated[timediff(@SystemTime) <= %d]]]",
		wasProvider, wasEventMaxAge.Milliseconds())
	// /uni:true writes UTF-16: without it wevtutil writes the ANSI code page
	// and turns characters outside it into look-alikes, so pool names such
	// as "Havuz-Ş" would no longer match.
	out, err := commandRunner(wevtutilPath(), "qe", "System", "/q:"+query,
		"/c:"+strconv.Itoa(wasEventLimit), "/rd:true", "/f:RenderedXml", "/uni:true")
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("wevtutil: %w", err)
	}
	return parseWASEvents(decodeUTF16(out))
}

// decodeUTF16 decodes little-endian UTF-16 with or without a byte order mark.
// Input that is not UTF-16 is returned as it is.
func decodeUTF16(b []byte) []byte {
	b = bytes.TrimPrefix(b, []byte{0xff, 0xfe})
	if len(b) < 2 || len(b)%2 != 0 || b[1] != 0 {
		return b
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return []byte(string(utf16.Decode(u)))
}

type wasEvent struct {
	System struct {
		EventID     string `xml:"EventID"`
		TimeCreated struct {
			SystemTime string `xml:"SystemTime,attr"`
		} `xml:"TimeCreated"`
	} `xml:"System"`
	Data []struct {
		Name  string `xml:"Name,attr"`
		Value string `xml:",chardata"`
	} `xml:"EventData>Data"`
	Message string `xml:"RenderingInfo>Message"`
}

// parseWASEvents parses the <Event> elements wevtutil prints back to back,
// newest first, and keeps the first one seen for each pool.
func parseWASEvents(data []byte) (map[string]Event, error) {
	latest := make(map[string]Event)
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return latest, fmt.Errorf("parse WAS events: %w", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "Event" {
			continue
		}
		var ev wasEvent
		if err := dec.DecodeElement(&ev, &start); err != nil {
			return latest, fmt.Errorf("parse WAS event: %w", err)
		}

		pool := ""
		for _, d := range ev.Data {
			if d.Name == "AppPoolID" {
				pool = strings.ToLower(strings.TrimSpace(d.Value))
			}
		}
		if pool == "" {
			continue
		}
		if _, seen := latest[pool]; seen {
			continue
		}
		id, _ := strconv.Atoi(strings.TrimSpace(ev.System.EventID))
		when, _ := time.Parse(time.RFC3339Nano, ev.System.TimeCreated.SystemTime)
		latest[pool] = Event{ID: id, Time: when, Message: shorten(ev.Message, maxEventMessage)}
	}
	return latest, nil
}

// shorten collapses whitespace and cuts s to at most n runes.
func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
