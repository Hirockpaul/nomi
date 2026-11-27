package agent

import (
	"context"
	"sort"

	"github.com/Hirockpaul/nomi/internal/runtime"
)

// Quiesce freezes every running computer, calls fn, and unfreezes them again,
// so a file-level backup sees each computer's disks in a consistent state. It
// holds each computer's lifecycle lock for the duration (no start, stop,
// checkpoint or rollback runs meanwhile). Computers are always unfrozen, even
// if fn fails or ctx is cancelled.
func (m *Manager) Quiesce(ctx context.Context, fn func() error) (err error) {
	cs, err := m.rt.List(ctx)
	if err != nil {
		return err
	}
	var names []string
	for _, c := range cs {
		names = append(names, c.Name)
	}
	sort.Strings(names) // fixed order: two concurrent quiesces cannot deadlock
	var frozen []string
	for _, n := range names {
		unlock := m.lock(n)
		defer unlock()
		c, ierr := m.rt.Inspect(ctx, n)
		if ierr != nil || c.State != runtime.StateRunning {
			continue
		}
		if perr := m.rt.Pause(ctx, n); perr != nil {
			err = perr
			break
		}
		frozen = append(frozen, n)
	}
	defer func() {
		for _, n := range frozen {
			if rerr := m.rt.Resume(context.WithoutCancel(ctx), n); rerr != nil && err == nil {
				err = rerr
			}
		}
	}()
	if err != nil {
		return err
	}
	return fn()
}
