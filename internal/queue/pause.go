package queue

import (
	"errors"
	"slices"
)

var (
	ErrPaused = errors.New("paused, resume it first")
	ErrFailed = errors.New("already failed, so there's nothing to pause")
)

// Pause holds an item until it's resumed, a running one stops shortly after
func (q Queue) Pause(id int) (it Item, changed bool, err error) {
	err = q.edit(func(f *file) error {
		i, err := f.find(id)
		if err != nil {
			return err
		}
		x := &f.Items[i]
		if x.State == Failed {
			return ErrFailed
		}
		changed = !x.Paused
		x.Paused, x.Quiet = true, true
		it = *x
		return nil
	})
	return it, changed, err
}

func (q Queue) Resume(id int) (it Item, changed bool, err error) {
	err = q.edit(func(f *file) error {
		i, err := f.find(id)
		if err != nil {
			return err
		}
		changed = f.Items[i].Paused
		f.Items[i].Paused = false
		it = f.Items[i]
		return nil
	})
	return it, changed, err
}

// PauseAll holds everything, now and added later
func (q Queue) PauseAll() (changed bool, err error) {
	err = q.edit(func(f *file) error {
		changed = !f.Paused
		f.Paused = true
		for i := range f.Items {
			f.Items[i].Quiet = true
		}
		return nil
	})
	return changed, err
}

// ResumeAll leaves items paused by themselves alone
func (q Queue) ResumeAll() (changed bool, err error) {
	err = q.edit(func(f *file) error {
		changed = f.Paused
		f.Paused = false
		return nil
	})
	return changed, err
}

func (q Queue) Paused() (bool, error) {
	f, err := q.read()
	return f.Paused, err
}

// Shown gives an item ready to print
func (i Item) Shown(all bool) Item {
	i.State, i.Paused, i.Quiet, i.Files = i.Status(all), false, false, nil
	return i
}

// Status is what to show for an item
func (i Item) Status(all bool) State {
	if i.State != Failed && (all || i.Paused) {
		return Held
	}
	return i.State
}

// Stopped picks out items the worker should let go of
func (w Worker) Stopped(ids []int) ([]int, error) {
	f, err := w.q.read()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id int) bool {
		i, err := f.find(id)
		return err == nil && !f.Paused && !f.Items[i].Paused
	}), nil
}
