package vehicle

import (
	"strings"
	"testing"
	"time"

	"github.com/hanzoai/commerce/util/val"
)

var now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func g80() Spec {
	return Spec{Make: "Examplar", Model: "Series 3", Generation: "G80", BodyStyle: "Saloon",
		Trim: "Sport", BumperVariant: "M Sport", Market: "EU", YearFrom: 2021, YearTo: 0}
}

func fields(t *testing.T, err error) []string {
	t.Helper()
	e, ok := err.(*val.Error)
	if !ok {
		t.Fatalf("err = %v (%T), want *val.Error", err, err)
	}
	out := make([]string, len(e.Fields))
	for i, x := range e.Fields {
		out[i] = x.(*val.FieldError).Field
	}
	return out
}

func TestValidate_AcceptsAWellFormedSpec(t *testing.T) {
	if err := Validate(g80(), now); err != nil {
		t.Fatalf("Validate = %v, want nil", err)
	}
}

func TestValidate_RequiresMakeModelGenerationAndYearFrom(t *testing.T) {
	err := Validate(Spec{}, now)
	got := strings.Join(fields(t, err), ",")
	if want := "generation,make,model,yearFrom"; got != want {
		t.Fatalf("problem fields = %s, want %s", got, want)
	}
}

func TestValidate_GenerationIsRequiredOnItsOwn(t *testing.T) {
	s := g80()
	s.Generation = "   "
	if got := fields(t, Validate(s, now)); len(got) != 1 || got[0] != "generation" {
		t.Fatalf("problem fields = %v, want [generation]", got)
	}
}

func TestValidate_YearRange(t *testing.T) {
	cases := []struct {
		name     string
		from, to int
		bad      string // field expected in the refusal, "" for none
	}{
		{"open ended", 2021, 0, ""},
		{"single year", 2021, 2021, ""},
		{"closed span", 2015, 2020, ""},
		{"announced next model year", 2028, 0, ""},
		{"too far ahead", 2029, 0, "yearFrom"},
		{"before any car", 1899, 0, "yearFrom"},
		{"to before from", 2021, 2020, "yearTo"},
		{"to far ahead", 2021, 2029, "yearTo"},
		{"to before any car", 2021, 1800, "yearTo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := g80()
			s.YearFrom, s.YearTo = c.from, c.to
			err := Validate(s, now)
			if c.bad == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if got := fields(t, err); len(got) != 1 || got[0] != c.bad {
				t.Fatalf("problem fields = %v, want [%s]", got, c.bad)
			}
		})
	}
}

func TestValidate_RefusesPartsWithNothingToSlugOrTooLong(t *testing.T) {
	s := g80()
	s.Trim = "---"
	s.Make = strings.Repeat("x", MaxPart+1)
	if got := strings.Join(fields(t, Validate(s, now)), ","); got != "make,trim" {
		t.Fatalf("problem fields = %s, want make,trim", got)
	}
}

func TestID_IsStableHumanReadableAndDeterministic(t *testing.T) {
	if got, want := ID(g80()), "examplar.series-3.g80.saloon.sport.m-sport.eu"; got != want {
		t.Fatalf("ID = %q, want %q", got, want)
	}
	// Spelling, case, spacing and the year span do not move it.
	s := g80()
	s.Make, s.Model, s.BumperVariant = "  EXAMPLAR ", "series   3", "m-SPORT"
	s.YearFrom, s.YearTo = 2019, 2024
	if ID(s) != ID(g80()) {
		t.Fatalf("ID(%+v) = %q, want %q", s, ID(s), ID(g80()))
	}
}

func TestID_ReadsPartsByPosition(t *testing.T) {
	a := Spec{Make: "Examplar", Model: "Series 3", Generation: "G80", Trim: "M Sport", YearFrom: 2021}
	b := Spec{Make: "Examplar", Model: "Series 3", Generation: "G80", BumperVariant: "M Sport", YearFrom: 2021}
	if ID(a) == ID(b) {
		t.Fatalf("trim M Sport and bumper M Sport are one id %q", ID(a))
	}
	if got, want := ID(a), "examplar.series-3.g80._.m-sport"; got != want {
		t.Fatalf("ID = %q, want %q", got, want)
	}
	if got, want := ID(b), "examplar.series-3.g80._._.m-sport"; got != want {
		t.Fatalf("ID = %q, want %q", got, want)
	}
}

func TestID_DropsOnlyTrailingGaps(t *testing.T) {
	s := Spec{Make: "Examplar", Model: "Series 3", Generation: "G80", YearFrom: 2021}
	if got, want := ID(s), "examplar.series-3.g80"; got != want {
		t.Fatalf("ID = %q, want %q", got, want)
	}
	s.Market = "EU"
	if got, want := ID(s), "examplar.series-3.g80._._._.eu"; got != want {
		t.Fatalf("ID = %q, want %q", got, want)
	}
}

func TestCovers(t *testing.T) {
	s := Spec{YearFrom: 2015, YearTo: 2020}
	for y, want := range map[int]bool{2014: false, 2015: true, 2020: true, 2021: false} {
		if got := s.Covers(y); got != want {
			t.Errorf("Covers(%d) = %v, want %v", y, got, want)
		}
	}
	open := Spec{YearFrom: 2021}
	if !open.Covers(2040) || open.Covers(2020) {
		t.Errorf("open-ended span wrong")
	}
}
