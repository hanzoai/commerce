package vehicle

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// This file is the vehicle's PURE rules: no datastore, no HTTP, no clock but the
// one passed in. They are what create/update validate against and what the
// stable id is derived from, so both are testable without a store.

const (
	// MinYear is the earliest model year the catalog accepts.
	MinYear = 1900
	// FutureYears is how far past the current year a model year may reach:
	// manufacturers announce the next model year before it starts.
	FutureYears = 2
	// MaxPart bounds every free-text identity part.
	MaxPart = 64
)

// Spec is the identity and the year span of one vehicle: everything a
// fitment verdict is about. Generation is the manufacturer's chassis or
// generation code ("G80", "F87", "MK7"); BumperVariant separates cars that share
// a body but not a bumper ("M Sport", "Standard", "Pre-LCI").
type Spec struct {
	Make          string `json:"make"`
	Model         string `json:"model"`
	Generation    string `json:"generation"`
	BodyStyle     string `json:"bodyStyle,omitempty"`
	Trim          string `json:"trim,omitempty"`
	BumperVariant string `json:"bumperVariant,omitempty"`
	Market        string `json:"market,omitempty"`
	YearFrom      int    `json:"yearFrom"`
	// YearTo is the last model year; 0 means still in production.
	YearTo int `json:"yearTo,omitempty"`
}

// Problem is one reason a Spec was refused.
type Problem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Problems is every reason a Spec was refused, and an error.
type Problems []Problem

func (p Problems) Error() string {
	parts := make([]string, len(p))
	for i, x := range p {
		parts[i] = x.Field + ": " + x.Message
	}
	return strings.Join(parts, "; ")
}

// Normalize trims every text part and collapses its inner whitespace, so
// "  M  Sport " and "M Sport" are one value before they are validated or turned
// into an id.
func Normalize(s Spec) Spec {
	s.Make = clean(s.Make)
	s.Model = clean(s.Model)
	s.Generation = clean(s.Generation)
	s.BodyStyle = clean(s.BodyStyle)
	s.Trim = clean(s.Trim)
	s.BumperVariant = clean(s.BumperVariant)
	s.Market = clean(s.Market)
	return s
}

func clean(v string) string { return strings.Join(strings.Fields(v), " ") }

// Validate reports every rule the (normalized) spec breaks, or nil. now fixes
// the newest model year that is still sane.
func Validate(s Spec, now time.Time) error {
	s = Normalize(s)
	var out Problems
	text := func(field, v string, required bool) {
		switch {
		case v == "" && required:
			out = append(out, Problem{field, "is required"})
		case v != "" && Slugify(v) == "":
			out = append(out, Problem{field, "must contain a letter or digit"})
		case len([]rune(v)) > MaxPart:
			out = append(out, Problem{field, fmt.Sprintf("must be at most %d characters", MaxPart)})
		}
	}
	text("make", s.Make, true)
	text("model", s.Model, true)
	text("generation", s.Generation, true)
	text("bodyStyle", s.BodyStyle, false)
	text("trim", s.Trim, false)
	text("bumperVariant", s.BumperVariant, false)
	text("market", s.Market, false)

	newest := now.UTC().Year() + FutureYears
	switch {
	case s.YearFrom == 0:
		out = append(out, Problem{"yearFrom", "is required"})
	case s.YearFrom < MinYear || s.YearFrom > newest:
		out = append(out, Problem{"yearFrom", fmt.Sprintf("must be between %d and %d", MinYear, newest)})
	}
	if s.YearTo != 0 {
		switch {
		case s.YearTo < MinYear || s.YearTo > newest:
			out = append(out, Problem{"yearTo", fmt.Sprintf("must be 0 (still in production) or between %d and %d", MinYear, newest)})
		case s.YearFrom != 0 && s.YearTo < s.YearFrom:
			out = append(out, Problem{"yearTo", "must not be before yearFrom"})
		}
	}

	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}

// Slugify lowercases v and folds every run of characters that are not letters or
// digits into one hyphen: "M Sport" and "m-sport" are one slug.
func Slugify(v string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(v) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			continue
		}
		dash = true
	}
	return b.String()
}

// ID is the stable, human-readable identity of a vehicle: its seven identity
// parts, slugified, in fixed positions joined by ".":
//
//	make.model.generation.bodyStyle.trim.bumperVariant.market
//
// An unstated part is "_" and trailing unstated parts are dropped, so a part is
// always read by its position: trim "M Sport" and bumper "M Sport" are different
// vehicles with different ids. Years are not part of the id: they describe the
// span, and correcting them must not orphan the fitment recorded against it.
func ID(s Spec) string {
	s = Normalize(s)
	parts := []string{
		Slugify(s.Make), Slugify(s.Model), Slugify(s.Generation),
		Slugify(s.BodyStyle), Slugify(s.Trim), Slugify(s.BumperVariant), Slugify(s.Market),
	}
	end := len(parts)
	for end > 0 && parts[end-1] == "" {
		end--
	}
	parts = parts[:end]
	for i, p := range parts {
		if p == "" {
			parts[i] = "_"
		}
	}
	return strings.Join(parts, ".")
}

// Covers reports whether model year y falls inside the spec's span.
func (s Spec) Covers(y int) bool {
	return y >= s.YearFrom && (s.YearTo == 0 || y <= s.YearTo)
}
