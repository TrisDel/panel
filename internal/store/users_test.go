package store

import (
	"context"
	"errors"
	"testing"
)

// A name gets mistyped, or a person changes theirs. Neither should mean losing
// the account and what the trail has recorded against it.
func TestDisplayNameCanBeChanged(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	id, err := s.CreateUser(ctx, "renamed_one", "Trsitan", "correct horse battery staple",
		[]string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisplayName(ctx, id, "Robin"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetUser(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.DisplayName != "Robin" {
		t.Errorf("display name = %q", got.DisplayName)
	}
	// The username is what every audit entry names, so it does not move.
	if got.Username != "renamed_one" {
		t.Errorf("username changed to %q", got.Username)
	}
}

func TestDisplayNameIsTrimmed(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	id, err := s.CreateUser(ctx, "someone", "x", "correct horse battery staple",
		[]string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisplayName(ctx, id, "  Padded Name \t"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetUser(ctx, id)
	if got.DisplayName != "Padded Name" {
		t.Errorf("display name = %q", got.DisplayName)
	}
}

func TestRenamingSomebodyWhoIsNotThereFails(t *testing.T) {
	s, _ := testStore(t)
	if err := s.SetDisplayName(context.Background(), 9999, "Nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}
