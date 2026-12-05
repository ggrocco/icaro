package hostsvc

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"icaro/internal/hosts"
	"icaro/internal/service"
)

// failing is a registry whose every call fails with err.
type failing struct{ err error }

func (f failing) List(context.Context) ([]Host, error)                { return nil, f.err }
func (f failing) Login(context.Context, Login) (*Host, error)         { return nil, f.err }
func (f failing) Logout(context.Context, string) error                { return f.err }
func (f failing) Workflows(context.Context, string) (*Listing, error) { return nil, f.err }

func TestErrorsMapToTheServiceVocabulary(t *testing.T) {
	ctx := context.Background()
	var br *service.BadRequest
	var up *service.Upstream
	for _, tc := range []struct {
		err   error
		check func(error) bool
	}{
		{nil, func(err error) bool { return err == nil }},
		{fmt.Errorf("%w: x", hosts.ErrNotFound), func(err error) bool { return errors.Is(err, service.ErrNotFound) }},
		{hosts.ErrInvalid, func(err error) bool { return errors.As(err, &br) }},
		{hosts.ErrRefused, func(err error) bool { return errors.As(err, &br) }},
		{hosts.ErrUnreachable, func(err error) bool { return errors.As(err, &up) }},
		{errors.New("other"), func(err error) bool { return err != nil && err.Error() == "other" }},
	} {
		s := New(failing{tc.err})
		_, e1 := s.List(ctx)
		_, e2 := s.Login(ctx, Login{})
		e3 := s.Logout(ctx, "a")
		_, e4 := s.Workflows(ctx, "")
		for i, err := range []error{e1, e2, e3, e4} {
			if !tc.check(err) {
				t.Errorf("%v (call %d): got %v", tc.err, i, err)
			}
		}
	}
}
