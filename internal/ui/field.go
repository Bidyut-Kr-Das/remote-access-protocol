package ui

import (
	"slices"
	"strings"
	"unicode"
)

// field is a one-line text box. sel means everything is selected.
type field struct {
	text  []rune
	caret int
	sel   bool
	max   int
	digit bool // keeps digits only, so pasted spaces and dashes drop out
}

func (f *field) String() string { return string(f.text) }

func (f *field) set(s string) {
	f.text, f.caret, f.sel = f.text[:0], 0, false
	f.insert(s)
}

// insert adds what of s is allowed and reports whether anything changed.
func (f *field) insert(s string) bool {
	clean := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || f.digit && (r < '0' || r > '9') {
			return -1
		}
		return r
	}, s))
	if len(clean) == 0 {
		return false
	}
	if f.sel {
		f.text, f.caret, f.sel = f.text[:0], 0, false
	}
	clean = clean[:min(len(clean), f.max-len(f.text))]
	f.text = slices.Insert(f.text, f.caret, clean...)
	f.caret += len(clean)
	return len(clean) > 0
}

// erase removes the selection, or the rune before (or after) the caret.
func (f *field) erase(forward bool) bool {
	from := f.caret - 1
	if forward {
		from = f.caret
	}
	switch {
	case f.sel && len(f.text) > 0:
		f.text, f.caret, f.sel = f.text[:0], 0, false
	case from >= 0 && from < len(f.text):
		f.text = slices.Delete(f.text, from, from+1)
		f.caret = from
	default:
		return false
	}
	return true
}

// move puts the caret at i; with something selected, the arrows collapse to that end.
func (f *field) move(i int) {
	f.caret, f.sel = min(max(i, 0), len(f.text)), false
}
