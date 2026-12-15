package main

import (
	"strings"
	"testing"
)

/* --confirm (1.139.0): the device name typed on the install page, in
 * place of the prompt; taken out of the arguments, both spellings, and
 * refused empty or without a disk. */
func TestConfirmIsTakenFromTheArguments(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		confirm string
		rest    string
		bad     bool
	}{
		{[]string{"/dev/sda"}, "", "/dev/sda", false},
		{[]string{"/dev/sda", "--confirm", "sda"}, "sda", "/dev/sda", false},
		{[]string{"--confirm=/dev/sda", "sda"}, "/dev/sda", "sda", false},
		{[]string{"/dev/sda", "--confirm"}, "", "", true},
		{[]string{"/dev/sda", "--confirm", " "}, "", "", true},
		{[]string{"/dev/sda", "--confirm="}, "", "", true},
		{[]string{"--confirm", "sda"}, "", "", true},
	} {
		c, rest, err := confirmFlag(tc.args)
		if (err != nil) != tc.bad || (!tc.bad && (c != tc.confirm || strings.Join(rest, " ") != tc.rest)) {
			t.Errorf("%v: %q %v %v", tc.args, c, rest, err)
		}
	}
}
