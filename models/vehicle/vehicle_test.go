package vehicle

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
	"github.com/hanzoai/commerce/util/val"
)

// dbFor builds the datastore from a namespaced CONTEXT, as production does
// (org.Namespaced(c) -> nscontext.WithNamespace): struct SetNamespace is a no-op
// for queries, so a test built any other way would not prove isolation.
func dbFor(ns string) *datastore.Datastore {
	return datastore.New(nscontext.WithNamespace(context.Background(), ns))
}

func TestCreateGetListRoundTrip(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-rt")

	v, err := Create(db, g80(), now)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	wantID := "examplar.series-3.g80.saloon.sport.m-sport.eu"
	if v.Id() != wantID {
		t.Fatalf("Id = %q, want %q", v.Id(), wantID)
	}

	got, err := Get(db, wantID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.CarModel != "Series 3" || got.Generation != "G80" || got.BumperVariant != "M Sport" || got.YearFrom != 2021 || got.YearTo != 0 {
		t.Fatalf("round trip = %+v", got.Spec())
	}

	other := g80()
	other.Generation, other.BumperVariant = "F30", ""
	if _, err := Create(db, other, now); err != nil {
		t.Fatalf("Create other: %v", err)
	}
	rows, err := List(db)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 2 || rows[0].Id() > rows[1].Id() {
		t.Fatalf("List = %d rows, want 2 ordered by id", len(rows))
	}
}

func TestCreateRefusesAnInvalidSpecAndStoresNothing(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-invalid")

	s := g80()
	s.Generation = ""
	if _, err := Create(db, s, now); err == nil {
		t.Fatalf("a vehicle with no generation was created")
	} else if _, ok := err.(*val.Error); !ok {
		t.Fatalf("err = %v (%T), want *val.Error", err, err)
	}
	if rows, _ := List(db); len(rows) != 0 {
		t.Fatalf("%d rows stored after a refused create", len(rows))
	}
}

func TestCreateIsNeverAnOverwrite(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-dup")

	if _, err := Create(db, g80(), now); err != nil {
		t.Fatal(err)
	}
	again := g80()
	again.Make = "EXAMPLAR" // the same car spelled differently: same id
	again.YearFrom = 1999
	if _, err := Create(db, again, now); !errors.Is(err, ErrExists) {
		t.Fatalf("second Create = %v, want ErrExists", err)
	}
	v, _ := Get(db, ID(g80()))
	if v.YearFrom != 2021 || v.Make != "Examplar" {
		t.Fatalf("the stored vehicle was overwritten: %+v", v.Spec())
	}
}

func TestConcurrentCreatesOfOneVehicleYieldExactlyOne(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-race")

	var wg sync.WaitGroup
	var mu sync.Mutex
	created, exists := 0, 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Create(db, g80(), now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case errors.Is(err, ErrExists):
				exists++
			default:
				t.Errorf("Create: %v", err)
			}
		}()
	}
	wg.Wait()
	if created != 1 || exists != 7 {
		t.Fatalf("created=%d exists=%d, want 1 and 7", created, exists)
	}
}

func TestSetYearsIsTheOnlyCorrectionAndIsValidated(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-years")

	if _, err := Create(db, g80(), now); err != nil {
		t.Fatal(err)
	}
	id := ID(g80())
	v, err := SetYears(db, id, 2019, 2024, now)
	if err != nil {
		t.Fatalf("SetYears: %v", err)
	}
	if v.Id() != id || v.YearFrom != 2019 || v.YearTo != 2024 || v.Make != "Examplar" {
		t.Fatalf("after SetYears = %+v id=%s", v.Spec(), v.Id())
	}
	if _, err := SetYears(db, id, 2024, 2019, now); err == nil {
		t.Fatalf("a span ending before it starts was accepted")
	}
	if got, _ := Get(db, id); got.YearFrom != 2019 || got.YearTo != 2024 {
		t.Fatalf("a refused change was stored: %+v", got.Spec())
	}
	if _, err := SetYears(db, "nope", 2019, 2024, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetYears of a missing vehicle = %v, want ErrNotFound", err)
	}
}

// One org's vehicles are invisible to another: not by id, not in a list, and the
// other org can create the same car without meeting the first org's row.
func TestTenantBoundary(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a, b := dbFor("fit-org-a"), dbFor("fit-org-b")

	if _, err := Create(a, g80(), now); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(b, ID(g80())); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org B Get of org A's vehicle = %v, want ErrNotFound", err)
	}
	if rows, err := List(b); err != nil || len(rows) != 0 {
		t.Fatalf("org B List = %d rows, err %v, want none", len(rows), err)
	}
	if _, err := SetYears(b, ID(g80()), 2000, 2001, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org B SetYears on org A's vehicle = %v, want ErrNotFound", err)
	}
	if _, err := Create(b, g80(), now); err != nil {
		t.Fatalf("org B could not create its own copy: %v", err)
	}
	if v, _ := Get(a, ID(g80())); v.YearFrom != 2021 {
		t.Fatalf("org A's vehicle changed by org B: %+v", v.Spec())
	}
}
