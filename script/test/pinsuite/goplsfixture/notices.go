package goplsfixture

import (
	"bytes"
	"fmt"
	"strings"
)

// Notice is one framed third-party license section.
type Notice struct {
	Path    string
	Version string
	Name    string
	Body    []byte
}

// FrameNotices renders the committed notice file's own format: header lines, then
// one framed body each.
func FrameNotices(header []byte, notices []Notice) []byte {
	out := [][]byte{header}
	for _, notice := range notices {
		line := fmt.Sprintf("=== %s %s %s bytes=%d sha256=%s\n",
			notice.Path, notice.Version, notice.Name, len(notice.Body), SHA256Hex(notice.Body))
		out = append(out, []byte(line), notice.Body, []byte("\n"))
	}
	return bytes.Join(out, nil)
}

// ReadNotices is the inverse of FrameNotices. It refuses a file whose frames do
// not rejoin byte for byte.
func ReadNotices(raw []byte) ([]byte, []Notice, error) {
	marker := []byte("=== ")
	first := bytes.Index(raw, marker)
	if first < 0 {
		return nil, nil, fmt.Errorf("no notice frame marker")
	}
	header := raw[:first]
	rest := raw[first:]
	var notices []Notice
	for len(rest) > 0 {
		following := bytes.Index(rest[len(marker):], marker)
		var frame, remainder []byte
		if following < 0 {
			frame = rest
			remainder = nil
		} else {
			cut := len(marker) + following
			frame = rest[:cut]
			remainder = rest[cut:]
		}
		rest = remainder
		newline := bytes.IndexByte(frame, '\n')
		if newline < 0 {
			return nil, nil, fmt.Errorf("a notice frame is not in the framed format: %q", frame)
		}
		line := string(frame[:newline])
		body := frame[newline+1:]
		fields := strings.Split(line, " ")
		if len(fields) != 6 || len(body) == 0 || body[len(body)-1] != '\n' {
			preview := line
			if len(preview) > 80 {
				preview = preview[:80]
			}
			return nil, nil, fmt.Errorf("a notice frame is not in the framed format: %q", preview)
		}
		notices = append(notices, Notice{
			Path: fields[1], Version: fields[2], Name: fields[3],
			Body: body[:len(body)-1],
		})
	}
	if !bytes.Equal(FrameNotices(header, notices), raw) {
		return nil, nil, fmt.Errorf("the notice frames do not rejoin into the file they came from")
	}
	return header, notices, nil
}
