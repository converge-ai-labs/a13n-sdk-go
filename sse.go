package a13n

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

var errTruncatedSSE = fmt.Errorf("%w: truncated SSE", ErrProtocol)

type sseParser struct {
	reader *bufio.Reader
	limit  int
	skipLF bool
	first  bool
}

func (p *sseParser) line() (string, error) {
	raw := make([]byte, 0, 128)
	for {
		b, err := p.reader.ReadByte()
		if err != nil {
			if err == io.EOF && len(raw) > 0 {
				// An unfinished code point can be a transport cut; an invalid
				// sequence already present in the prefix cannot.
				for len(raw) > 0 && utf8.FullRune(raw) {
					r, size := utf8.DecodeRune(raw)
					if r == utf8.RuneError && size == 1 {
						return "", fmt.Errorf("%w: invalid SSE UTF-8", ErrProtocol)
					}
					raw = raw[size:]
				}
				return "", fmt.Errorf("%w line", errTruncatedSSE)
			}
			return "", err
		}
		if p.skipLF {
			p.skipLF = false
			if b == '\n' {
				continue
			}
		}
		if b == '\r' || b == '\n' {
			p.skipLF = b == '\r'
			if !utf8.Valid(raw) {
				return "", fmt.Errorf("%w: invalid SSE UTF-8", ErrProtocol)
			}
			return string(raw), nil
		}
		raw = append(raw, b)
		if p.limit > 0 && len(raw) > p.limit {
			return "", fmt.Errorf("%w: oversized SSE line", ErrProtocol)
		}
	}
}

type sseEvent struct {
	event, cursor string
	hasID         bool
	data          []byte
}

func (p *sseParser) nextEvent() (sseEvent, error) {
	var data []string
	event, cursor := "", ""
	hasID, size := false, 0
	for {
		line, err := p.line()
		if err != nil {
			if err == io.EOF && (len(data) > 0 || event != "" || hasID) {
				return sseEvent{}, fmt.Errorf("%w frame", errTruncatedSSE)
			}
			return sseEvent{}, err
		}
		if p.first {
			line = strings.TrimPrefix(line, "\ufeff")
			p.first = false
		}
		size += len(line) + 1
		if p.limit > 0 && size > p.limit {
			return sseEvent{}, fmt.Errorf("%w: oversized SSE frame", ErrProtocol)
		}
		if line == "" {
			if len(data) > 0 {
				return sseEvent{event, cursor, hasID, []byte(strings.Join(data, "\n"))}, nil
			}
			event, cursor, hasID, size = "", "", false, 0
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "id":
			cursor, hasID = value, true
		case "data":
			data = append(data, value)
		}
	}
}
