package party

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// footerBytes is the size of the JSON at the end of every export object,
	// padded with spaces. It follows the original portraits.
	footerBytes = 64 << 10

	maxMembers       = 12
	maxCompanions    = 4
	maxText          = 80
	exportedAtLayout = "2006-01-02T15:04:05Z"
)

var (
	worldPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	exportPattern   = regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`)
	portraitPattern = regexp.MustCompile(`^m(?:[1-9]|1[0-2])(?:c[1-4])?$`)
	summaryPattern  = regexp.MustCompile(`^Level [0-9]+ [^ ]`)
)

// Manifest is a world's party as The Lobby reads it.
type Manifest struct {
	Export     string   `json:"export"`
	ExportedAt string   `json:"exported_at"`
	Members    []Member `json:"members"`
}

type Member struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Summary    string      `json:"summary,omitempty"`
	Portrait   bool        `json:"portrait"`
	Companions []Companion `json:"companions"`
}

type Companion struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Portrait bool   `json:"portrait"`
}

// footer is what the host writes after the originals. Lengths holds the size of
// each, a member's before its companions', and never leaves the controller.
type footer struct {
	Manifest Manifest `json:"manifest"`
	Lengths  []int64  `json:"lengths"`
}

// span is an inclusive range of bytes, as HTTP counts them.
type span struct{ first, last int64 }

// parseFooter validates a footer and places each original by its actor's ID.
// size is what the whole object must measure.
func parseFooter(data []byte) (manifest *Manifest, originals map[string]span, size int64, err error) {
	if len(data) != footerBytes {
		return nil, nil, 0, ErrInvalidExport
	}
	var f footer
	written := jsontext.Value(bytes.TrimRight(data, " "))
	if !bytes.HasSuffix(written, []byte("}")) || json.Unmarshal(written, &f) != nil || !sameJSON(written, f) {
		return nil, nil, 0, ErrInvalidExport
	}

	originals = map[string]span{}
	lengths := f.Lengths
	place := func(id, want, name string, portrait bool) bool {
		if id != want || !validText(name) {
			return false
		}
		if !portrait {
			return true
		}
		if len(lengths) == 0 || lengths[0] < 1 || lengths[0] > MaxOriginalBytes {
			return false
		}
		originals[id] = span{size, size + lengths[0] - 1}
		size += lengths[0]
		lengths = lengths[1:]
		return true
	}

	m := &f.Manifest
	at, err := time.Parse(exportedAtLayout, m.ExportedAt)
	valid := err == nil && at.Format(exportedAtLayout) == m.ExportedAt &&
		exportPattern.MatchString(m.Export) && len(m.Members) <= maxMembers
	for i, member := range m.Members {
		id := fmt.Sprintf("m%d", i+1)
		valid = valid && place(member.ID, id, member.Name, member.Portrait) && len(member.Companions) <= maxCompanions &&
			(member.Summary == "" || validText(member.Summary) && summaryPattern.MatchString(member.Summary))
		for j, companion := range member.Companions {
			valid = valid && place(companion.ID, fmt.Sprintf("%sc%d", id, j+1), companion.Name, companion.Portrait)
		}
	}
	if !valid || len(lengths) != 0 {
		return nil, nil, 0, ErrInvalidExport
	}
	return m, originals, size + footerBytes, nil
}

// sameJSON says whether f holds everything in written and nothing else, so a
// missing, null or unknown field is refused rather than dropped or defaulted.
func sameJSON(written jsontext.Value, f footer) bool {
	data, err := json.Marshal(f)
	read := jsontext.Value(data)
	return err == nil && read.Canonicalize() == nil && written.Canonicalize() == nil && bytes.Equal(read, written)
}

// validText holds a name or summary to what the host's text() in
// foundry-party.cjs writes: trimmed, single-spaced and free of control characters.
func validText(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= maxText &&
		strings.Trim(s, " ") == s && !strings.Contains(s, "  ") &&
		!strings.ContainsFunc(s, func(c rune) bool {
			return unicode.IsControl(c) || c != ' ' && unicode.Is(unicode.Z, c)
		})
}
