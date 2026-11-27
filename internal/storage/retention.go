package storage

import (
	"context"
	"sort"
)

// Expired returns the snapshots that retention removes: every auto snapshot except the
// newest keepAuto. Stop snapshots are always kept (the newest stop snapshot is what a
// resume boots from), as are saved and base entries.
func Expired(snaps []SnapshotInfo, keepAuto int) []SnapshotInfo {
	autos := make([]SnapshotInfo, 0, len(snaps))
	for _, s := range snaps {
		if s.Kind == KindAuto {
			autos = append(autos, s)
		}
	}
	sort.SliceStable(autos, func(i, j int) bool { return autos[i].CreatedAt.After(autos[j].CreatedAt) })
	if keepAuto < 0 {
		keepAuto = 0
	}
	if len(autos) <= keepAuto {
		return nil
	}
	return autos[keepAuto:]
}

// Prune applies Expired to a sandbox and deletes the result. It returns the deleted refs;
// a failure on one snapshot does not stop the others (the first error is returned).
func Prune(ctx context.Context, b Backend, sandboxID string, keepAuto int) ([]string, error) {
	snaps, err := b.ListSnapshots(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	var deleted []string
	var first error
	for _, s := range Expired(snaps, keepAuto) {
		if err := b.DeleteSnapshot(ctx, s.Ref); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		deleted = append(deleted, s.Ref)
	}
	return deleted, first
}
