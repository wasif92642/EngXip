package store

import (
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

// A snapshot is shared and read without locks, so an update must never change
// one that was already handed out.
func TestSnapshotIsStableAcrossUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	add := func(n string) error {
		return f.Update(func(d *Data) error {
			kept = []string{n}
			d.Extensions[n] = Extension{Number: n}
			d.Queues["q"] = Queue{Name: "q", Members: kept}
			return nil
		})
	}
	if err := add("100"); err != nil {
		t.Fatal(err)
	}
	old := f.Snapshot()
	// The caller of Update still holds what it put in.
	kept[0] = "changed afterwards"
	if got := f.Snapshot().Queues["q"].Members[0]; got != "100" {
		t.Fatalf("an update shares memory with its caller: %q", got)
	}
	if err := add("101"); err != nil {
		t.Fatal(err)
	}
	if len(old.Extensions) != 1 || old.Queues["q"].Members[0] != "100" {
		t.Fatalf("old snapshot changed: %+v", old)
	}
	if len(f.Snapshot().Extensions) != 2 {
		t.Fatal("new snapshot lacks the update")
	}

	// A refused update changes nothing.
	if err := f.Update(func(d *Data) error { delete(d.Extensions, "100"); return errors.New("no") }); err == nil {
		t.Fatal("error lost")
	}
	if len(f.Snapshot().Extensions) != 2 {
		t.Fatal("a refused update was applied")
	}
	// And the file holds what Snapshot returns.
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Snapshot().Extensions) != 2 {
		t.Fatal("reopened store differs")
	}
}

func TestSnapshotDuringUpdates(t *testing.T) { // meaningful with -race
	f, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 50 {
			_ = f.Update(func(d *Data) error {
				n := strconv.Itoa(100 + i)
				d.Extensions[n] = Extension{Number: n}
				return nil
			})
		}
	}()
	go func() {
		defer wg.Done()
		for range 2000 {
			for n, e := range f.Snapshot().Extensions {
				if n != e.Number {
					t.Error("torn snapshot")
					return
				}
			}
		}
	}()
	wg.Wait()
}

// Reading the store is on the path of every call; its cost must not grow with
// the number of extensions.
func BenchmarkSnapshot(b *testing.B) {
	f, err := Open(filepath.Join(b.TempDir(), "state.json"))
	if err != nil {
		b.Fatal(err)
	}
	err = f.Update(func(d *Data) error {
		for i := range 2000 {
			n := strconv.Itoa(10000 + i)
			d.Extensions[n] = Extension{Number: n, HA1: HA1(n, "r", "p")}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if len(f.Snapshot().Extensions) != 2000 {
			b.Fatal("lost extensions")
		}
	}
}
