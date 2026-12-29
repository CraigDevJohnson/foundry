package party

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func pad(text string) []byte {
	return []byte(text + strings.Repeat(" ", footerBytes-len(text)))
}

// valid has a portrait for a member, none for the next, and one for that
// member's companion.
const valid = `{"manifest":{"export":"test-1","exported_at":"2026-12-26T23:15:04Z","members":[` +
	`{"id":"m1","name":"Sky","portrait":true,"companions":[]},` +
	`{"id":"m2","name":"Zoë <3","summary":"Level 5 dwarf cleric","portrait":false,"companions":[{"id":"m2c1","name":"Pebble","portrait":true}]}` +
	`]},"lengths":[2345,12000000]}`

func TestFooterPlacesOriginals(t *testing.T) {
	manifest, originals, size, err := parseFooter(pad(valid))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]span{"m1": {0, 2344}, "m2c1": {2345, 12_002_344}}
	if !maps.Equal(originals, want) || size != 12_002_345+footerBytes {
		t.Errorf("originals %v, size %d", originals, size)
	}
	if manifest.Export != "test-1" || manifest.Members[1].Summary != "Level 5 dwarf cleric" || manifest.Members[1].Name != "Zoë <3" {
		t.Errorf("%+v", manifest)
	}
	// Field order and escapes are the writer's choice.
	if _, _, _, err := parseFooter(pad(`{"lengths":[],"manifest":{"members":[],"exported_at":"2026-12-26T23:15:04Z","export":"\u0061"}}`)); err != nil {
		t.Errorf("an empty party: %v", err)
	}
}

func TestLargestPartyFitsTheFooter(t *testing.T) {
	name := strings.Repeat("🐉", maxText)
	var members, lengths []string
	for i := 1; i <= maxMembers; i++ {
		var companions []string
		for j := 1; j <= maxCompanions; j++ {
			companions = append(companions, fmt.Sprintf(`{"id":"m%dc%d","name":"%s","portrait":true}`, i, j, name))
		}
		summary := "Level 20 " + strings.Repeat("🐉", maxText-9)
		members = append(members, fmt.Sprintf(`{"id":"m%d","name":"%s","summary":"%s","portrait":true,"companions":[%s]}`, i, name, summary, strings.Join(companions, ",")))
	}
	for range maxMembers * (1 + maxCompanions) {
		lengths = append(lengths, "12000000")
	}
	text := `{"manifest":{"export":"` + strings.Repeat("a", 40) + `","exported_at":"2026-12-26T23:15:04Z","members":[` + strings.Join(members, ",") + `]},"lengths":[` + strings.Join(lengths, ",") + `]}`
	_, originals, size, err := parseFooter(pad(text))
	if err != nil || len(originals) != 60 || size != 720_000_000+footerBytes {
		t.Fatalf("%d originals, size %d, err %v", len(originals), size, err)
	}
}

func TestInvalidFooters(t *testing.T) {
	change := func(old, new string) []byte {
		if strings.Count(valid, old) != 1 {
			t.Fatalf("%q is not in the footer once", old)
		}
		return pad(strings.Replace(valid, old, new, 1))
	}
	companions := func(n int) string {
		var all []string
		for j := 1; j <= n; j++ {
			all = append(all, fmt.Sprintf(`{"id":"m1c%d","name":"Pebble","portrait":false}`, j))
		}
		return `"portrait":true,"companions":[` + strings.Join(all, ",") + "]"
	}
	var members []string
	for i := 1; i <= maxMembers+1; i++ {
		members = append(members, fmt.Sprintf(`{"id":"m%d","name":"Sky","portrait":false,"companions":[]}`, i))
	}
	if _, _, _, err := parseFooter(change(`"portrait":true,"companions":[]`, companions(maxCompanions))); err != nil {
		t.Fatalf("four companions: %v", err)
	}

	for name, data := range map[string][]byte{
		"empty":                    pad(""),
		"short":                    pad(valid)[1:],
		"long":                     append(pad(valid), ' '),
		"not JSON":                 pad("nonsense"),
		"cut off":                  pad(valid[:len(valid)-1]),
		"more after the JSON":      pad(valid + "{}"),
		"padded with newlines":     []byte(valid + strings.Repeat("\n", footerBytes-len(valid))),
		"invalid UTF-8":            change("Sky", "Sk\xff"),
		"lone surrogate":           change("Sky", `\ud800`),
		"null":                     pad("null"),
		"no manifest":              pad(`{"lengths":[]}`),
		"no lengths":               change(`,"lengths":[2345,12000000]`, ""),
		"null lengths":             pad(`{"manifest":{"export":"a","exported_at":"2026-12-26T23:15:04Z","members":[]},"lengths":null}`),
		"null members":             pad(`{"manifest":{"export":"a","exported_at":"2026-12-26T23:15:04Z","members":null},"lengths":[]}`),
		"unknown footer field":     change(`"lengths"`, `"path":"x","lengths"`),
		"unknown member field":     change(`"name":"Sky"`, `"name":"Sky","_id":"x"`),
		"unknown companion field":  change(`"name":"Pebble"`, `"name":"Pebble","summary":"Level 5 dwarf cleric"`),
		"repeated field":           change(`"name":"Sky"`, `"name":"Sky","name":"Sky"`),
		"field in another case":    change(`"name":"Sky"`, `"Name":"Sky"`),
		"no portrait field":        change(`"name":"Zoë <3","summary":"Level 5 dwarf cleric","portrait":false`, `"name":"Zoë <3"`),
		"no companions field":      change(`"portrait":true,"companions":[]`, `"portrait":true`),
		"null companions":          change(`"portrait":true,"companions":[]`, `"portrait":true,"companions":null`),
		"empty summary":            change("Level 5 dwarf cleric", ""),
		"other summary":            change("Level 5 dwarf cleric", "Played by someone"),
		"long summary":             change("cleric", strings.Repeat("c", maxText)),
		"empty export ID":          change("test-1", ""),
		"long export ID":           change("test-1", strings.Repeat("a", 41)),
		"export ID with a slash":   change("test-1", "test/1"),
		"local time":               change("04Z", "04-07:00"),
		"fractional seconds":       change("04Z", "04.5Z"),
		"no such day":              change("12-26", "02-30"),
		"no such time":             change("23:15", "24:15"),
		"IDs out of order":         change(`"id":"m1"`, `"id":"m2"`),
		"another member's ID":      change(`"id":"m2c1"`, `"id":"m1c1"`),
		"Foundry ID":               change(`"id":"m1"`, `"id":"Actor.abc"`),
		"empty name":               change("Sky", ""),
		"long name":                change("Sky", strings.Repeat("é", maxText+1)),
		"name with a line break":   change("Sky", `S\nky`),
		"name with a line mark":    change("Sky", `S\u2028ky`),
		"name with an odd space":   change("Sky", `S\u00a0ky`),
		"name with two spaces":     change("Sky", "S  ky"),
		"name with an end space":   change("Sky", "Sky "),
		"13 members":               pad(`{"manifest":{"export":"a","exported_at":"2026-12-26T23:15:04Z","members":[` + strings.Join(members, ",") + `]},"lengths":[]}`),
		"5 companions":             change(`"portrait":true,"companions":[]`, companions(maxCompanions+1)),
		"a length too few":         change(",12000000", ""),
		"a length too many":        change("12000000", "12000000,1"),
		"zero length":              change("2345", "0"),
		"negative length":          change("2345", "-1"),
		"length over 12 MB":        change("12000000", "12000001"),
		"length with a fraction":   change("2345", "2345.5"),
		"length as a string":       change("2345", `"2345"`),
		"length past a 64-bit int": change("2345", "99999999999999999999"),
	} {
		if manifest, _, _, err := parseFooter(data); !errors.Is(err, ErrInvalidExport) || manifest != nil {
			t.Errorf("%s: %+v, %v", name, manifest, err)
		}
	}
}
