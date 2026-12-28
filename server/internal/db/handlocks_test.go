package db

import (
	"context"
	"reflect"
	"testing"
)

func TestHandLocksAreNotedAndDropped(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	for _, fields := range [][]string{{"title", "tag.MOOD"}, {"title"}} {
		if err := d.NoteHandLocks(ctx, "I1", fields); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.NoteHandLocks(ctx, "I2", []string{"year"}); err != nil {
		t.Fatal(err)
	}
	read := func(want map[string][]string, pids ...string) {
		t.Helper()
		got, err := d.HandLocks(ctx, pids)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("notes on %v = %v, %v; want %v", pids, got, err, want)
		}
	}
	read(map[string][]string{"I1": {"tag.MOOD", "title"}, "I2": {"year"}}, "I1", "I2", "I3")
	if err := d.DropHandLocks(ctx, "I1", []string{"title", "year"}); err != nil {
		t.Fatal(err)
	}
	read(map[string][]string{"I1": {"tag.MOOD"}}, "I1")
	read(map[string][]string{"I2": {"year"}}, "I2")
}
