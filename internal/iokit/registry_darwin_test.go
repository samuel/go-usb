package iokit

import (
	"errors"
	"fmt"
	"testing"

	ioreg "samuelks.com/iokit"
)

func TestRetryRegistry(t *testing.T) {
	changed := fmt.Errorf("walk: %w", ioreg.ErrIteratorInvalid)
	other := errors.New("other")
	for _, tc := range []struct {
		name  string
		errs  []error // returned in order, the last one repeatedly
		calls int
		want  error
	}{
		{"success", []error{nil}, 1, nil},
		{"changed once", []error{changed, nil}, 2, nil},
		{"always changing", []error{changed}, registryAttempts, ioreg.ErrIteratorInvalid},
		{"other error", []error{other}, 1, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, err := retryRegistry(func() (int, error) {
				err := tc.errs[min(calls, len(tc.errs)-1)]
				calls++
				return calls, err
			})
			if calls != tc.calls || got != calls || !errors.Is(err, tc.want) {
				t.Errorf("%d calls returned %d, %v; want %d calls and %v", calls, got, err, tc.calls, tc.want)
			}
		})
	}
}
