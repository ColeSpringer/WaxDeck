package service

import (
	"slices"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// Each tag group writes under its own endpoint's options, a removal and
// the mark always forced, and a group joins only the one before it, only
// when their options are equal and they share no key.
func TestADraftsTagsAreWrittenByOptionSet(t *testing.T) {
	yes, no := true, false
	sets := map[string][]string{"MOOD": {"calm"}, "AAA": {"x"}}
	for _, c := range []struct {
		name  string
		draft MetadataCommitDTO
		want  []waxbin.TagEditOptions
		rows  []int
		typed int
		keys  [][]string // the keys of each write, in order, when the case names them
	}{
		{"locked sets, a removal and the mark: three writes", MetadataCommitDTO{
			TagSets: sets, TagRemoves: []string{"OLD"}, Unofficial: &yes,
			Params: MetadataEditParams{Lock: true, WriteBack: true},
		}, []waxbin.TagEditOptions{
			{Lock: model.LockOn, WriteBack: true},
			{Lock: model.LockOff, Force: true, WriteBack: true},
			{Lock: model.LockOn, Force: true, WriteBack: true},
		}, []int{2, 1, 1}, 2, nil},
		{"forced unlocked sets, a removal and a cleared mark: one write", MetadataCommitDTO{
			TagSets: sets, TagRemoves: []string{"OLD"}, Unofficial: &no,
			Params: MetadataEditParams{Force: true},
		}, []waxbin.TagEditOptions{
			{Lock: model.LockOff, Force: true},
		}, []int{4}, 2, nil},
		{"locked forced sets and the mark apart from them by a removal: three", MetadataCommitDTO{
			TagSets: sets, TagRemoves: []string{"OLD"}, Unofficial: &yes,
			Params: MetadataEditParams{Lock: true, Force: true},
		}, []waxbin.TagEditOptions{
			{Lock: model.LockOn, Force: true},
			{Lock: model.LockOff, Force: true},
			{Lock: model.LockOn, Force: true},
		}, []int{2, 1, 1}, 2, nil},
		{"a removal alone is forced", MetadataCommitDTO{
			TagRemoves: []string{"OLD"}, Params: MetadataEditParams{Lock: true},
		}, []waxbin.TagEditOptions{
			{Lock: model.LockOff, Force: true},
		}, []int{1}, 0, nil},
		{"the release-status row removed while the mark goes off: removal, then the mark", MetadataCommitDTO{
			TagRemoves: []string{"OLD", "RELEASESTATUS"}, Unofficial: &no,
		}, []waxbin.TagEditOptions{
			{Lock: model.LockOff, Force: true},
			{Lock: model.LockOff, Force: true},
		}, []int{2, 1}, 0, [][]string{{"OLD", "RELEASESTATUS"}, {"RELEASESTATUS"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := tagWrites(c.draft)
			if len(got) != len(c.want) {
				t.Fatalf("%d writes, want %d: %+v", len(got), len(c.want), got)
			}
			for i, w := range got {
				if w.opts != c.want[i] || len(w.rows) != c.rows[i] || len(w.edits) != c.rows[i] {
					t.Errorf("write %d = %+v with %d rows, want %+v with %d", i, w.opts, len(w.rows), c.want[i], c.rows[i])
				}
			}
			for i, keys := range c.keys {
				var got2 []string
				for _, e := range got[i].edits {
					got2 = append(got2, e.Key)
				}
				if !slices.Equal(got2, keys) {
					t.Errorf("write %d keys = %v, want %v", i, got2, keys)
				}
			}
			if got[0].typed != c.typed {
				t.Errorf("typed = %d, want %d", got[0].typed, c.typed)
			}
		})
	}
}
