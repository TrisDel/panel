package store

import (
	"context"
	"time"
)

/* Two-factor across the fleet (1.177.0; design/appliances.md, decisions
 * 337-338). The panels sharing accounts share each account's two-factor
 * key (decision 83); now also what is done with it. A code used at a
 * sign-in here is used on them too, so it cannot be given again on another
 * in its 30 seconds; and a wrong code here counts there, so the five that
 * lock an account are five in all. The fleet carries the news
 * (internal/api/totp_fleet.go); this is what each end does with it. */

// TOTPEvent is a code used, or a wrong one given, at a sign-in.
type TOTPEvent struct {
	Username string    `json:"username"`
	Step     int64     `json:"step,omitempty"`  // the code's step, when it was used
	Wrong    bool      `json:"wrong,omitempty"` // a wrong code, or one used already
	Outside  bool      `json:"outside,omitempty"`
	At       time.Time `json:"at"`
}

// OnTOTP is told of every code used or wrong at a sign-in here.
func (s *Store) OnTOTP(f func(TOTPEvent)) {
	s.shareMu.Lock()
	s.totpSaid = f
	s.shareMu.Unlock()
}

func (s *Store) sayTOTP(e TOTPEvent) {
	s.shareMu.Lock()
	f := s.totpSaid
	s.shareMu.Unlock()
	if f != nil {
		f(e)
	}
}

/* TOTPElsewhere takes in what another panel sharing accounts says happened
 * there: a code's step as used here too -- only ever later, never undone --
 * or a wrong code counted against the account as one given here would be,
 * from outside or at home as it was there. It says whether the account is
 * here with a second factor; one that is not is left alone. */
func (s *Store) TOTPElsewhere(ctx context.Context, e TOTPEvent) bool {
	u, err := s.userByName(ctx, e.Username)
	if err != nil || !u.TOTPEnabled {
		return false
	}
	if !e.Wrong {
		if e.Step > 0 {
			s.useTOTPStep(ctx, u.ID, e.Step)
		}
		return true
	}
	if e.Outside {
		s.noteFailedOutside(ctx, u.ID, time.Now())
	} else {
		s.noteFailedLogin(ctx, u.ID, time.Now())
	}
	return true
}
