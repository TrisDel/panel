// Command panelctl administers the panel from the console.
//
// It exists so that the first account, and any recovery after a lockout, does
// not depend on the web interface being reachable. It talks to the database
// directly and runs as the same user as panel-api.
package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"panel/internal/fleet"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"panel/internal/conf"
	"panel/internal/secret"
	"panel/internal/store"
	"panel/internal/tty"
)

/* Set by the release build with -X main.version.
 *
 * Every other binary declares this and panelctl did not, so the linker
 * flag the release script passes had nothing to write to and the value
 * stayed "dev" -- harmless until `panelctl upgrade status` started
 * reporting which version is running.
 */
var version = "dev"

func main() {
	confPath := flag.String("f", "/etc/panel/panel.conf", "configuration file")
	showVersion := flag.Bool("version", false,
		"print the version of this binary and exit")
	flag.Usage = usage
	flag.Parse()

	/* Before anything else, and before the configuration is read.
	 *
	 * The broker runs this to find out what version is *installed*, which
	 * is not always what is running -- after an upgrade that has not been
	 * restarted the two differ, and that difference is the reason a
	 * restart is owed. Asking the binary is better than recording the
	 * version in a file beside it, which would be a second thing to keep
	 * in step.
	 */
	if *showVersion {
		fmt.Println(version)
		return
	}

	args := flag.Args()
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}

	/* Making a module bundle (1.94.0) needs no configuration and no
	 * database: it is often run on a machine that is not a panel at all. */
	if args[0] == "bundle" {
		if err := bundleCmd(*confPath, args[1:]); err != nil {
			die(err)
		}
		return
	}

	/* Certifying an app (1.109.0) needs no configuration or database
	 * either: root, podman and the app's ports. See certifyCmd. */
	if args[0] == "certify" {
		if err := certifyCmd(args[1:]); err != nil {
			die(err)
		}
		return
	}

	c, err := conf.Load(*confPath)
	if err != nil {
		die(err)
	}

	/* The upgrade boot check runs before the database is opened.
	 *
	 * It is what the init script calls before starting the panel, and the
	 * situation it exists for is a panel that will not start -- which may
	 * well be a panel that cannot open its database. Requiring the
	 * database first would make the recovery depend on the thing being
	 * recovered from.
	 */
	if args[0] == "upgrade" {
		if err := upgradeCmd(c, args[1:]); err != nil {
			die(err)
		}
		return
	}
	/* Working out what the ports are, which needs no database either --
	 * it runs before there is one. See ifacesCmd. */
	/* Putting this machine onto a disk, which needs no database either and
	 * is the one operation here that cannot be undone. See installCmd. */
	if args[0] == "install" {
		if err := installCmd(c, args[1:]); err != nil {
			die(err)
		}
		return
	}
	if args[0] == "ifaces" {
		if err := ifacesCmd(c, args[1:]); err != nil {
			die(err)
		}
		return
	}
	/* The restore boot check, for the same reason and with one extra
	 * wrinkle: undoing a restore has two halves and only the files half is
	 * free of the database. See restoreCmd. */
	if args[0] == "restore" {
		if err := restoreCmd(c, args[1:]); err != nil {
			die(err)
		}
		return
	}

	dbPath := c.Str("db", "/var/db/panel/panel.db")
	// The first admin is usually created before panel-api has ever run, so
	// panelctl has to be able to bring the database into existence itself.
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		die(err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		die(err)
	}
	defer st.Close()

	ctx := context.Background()
	switch args[0] {
	case "user":
		err = userCmd(ctx, st, args[1:])
	case "role":
		err = roleCmd(ctx, st, args[1:])
	case "audit":
		err = auditCmd(ctx, st, args[1:])
	case "traffic":
		err = trafficCmd(ctx, st, args[1:])
	case "pair":
		err = pairCmd(ctx, st, filepath.Dir(dbPath), c, args[1:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		die(err)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: panelctl [-f conf] command

  user add <name> [-roles admin] [-display "Full Name"]
  user list
  user passwd <name>
  user roles <name> <role>[,<role>...]
  user disable <name>
  user enable <name>
  user totp <name>            enrol a second factor and print the otpauth URI
  user totp-remove <name>     take an account's second factor away (a lost phone)
  role list
  role grant <role> <permission>...    e.g. role grant operator "sys.**"
  role revoke <role> <permission>...
  upgrade status              what version is running, and any pending upgrade
  upgrade confirm             keep an upgrade that is waiting
  upgrade revert              put the previous version back
  upgrade boot-check          for the init script; undoes an unconfirmed upgrade
  restore status              whether a restore is waiting, and what it replaced
  restore confirm             keep a restore that is waiting
  restore revert              undo a restore now, files and accounts
  restore boot-check          for the init script; undoes an unconfirmed restore
  ifaces up                   every port a DHCP client, and up
  ifaces detect               which port is the uplink, by trying (reports only)
  install [<disk>]            put this machine onto a disk; lists them first
  bundle make -module <id> -suite <codename> -arch <arch> [-mirror URL] [-o file]
                              a module's packages from a Debian mirror, for a
                              device without internet (Modules page, "Install
                              from a bundle file")
  certify <app> [-o file]     run an app from the catalogue as the panel would, check
                              it, and write a report to send in (as root; the
                              app's ports must be free)
  audit tail [-n 20]
  pair code                   a code to type on another panel's Panels page,
                              to pair the two (valid ten minutes, used once)
  traffic                     whether traffic is being recorded, and rolled up
`)
}

func userCmd(ctx context.Context, st *store.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("user: expected a subcommand")
	}
	switch args[0] {
	case "list":
		users, err := st.ListUsers(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tUSERNAME\tROLES\t2FA\tSTATE")
		for _, u := range users {
			state := "enabled"
			if u.Disabled {
				state = "disabled"
			}
			totp := "-"
			if u.TOTPEnabled {
				totp = "yes"
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n",
				u.ID, u.Username, strings.Join(u.Roles, ","), totp, state)
		}
		return tw.Flush()

	case "add":
		fs := flag.NewFlagSet("user add", flag.ExitOnError)
		roles := fs.String("roles", "admin", "comma separated roles")
		display := fs.String("display", "", "display name")
		if len(args) < 2 {
			return errors.New("user add: expected a username")
		}
		name := args[1]
		fs.Parse(args[2:])

		pw, err := readNewPassword()
		if err != nil {
			return err
		}
		id, err := st.CreateUser(ctx, name, *display, pw, splitCSV(*roles))
		if errors.Is(err, store.ErrDuplicate) {
			return fmt.Errorf("%s already exists", name)
		}
		if err != nil {
			return err
		}
		fmt.Printf("created %s (id %d) with roles %s\n", name, id, *roles)
		return nil

	case "passwd", "roles", "disable", "enable", "totp", "totp-remove":
		if len(args) < 2 {
			return fmt.Errorf("user %s: expected a username", args[0])
		}
		u, err := findUser(ctx, st, args[1])
		if err != nil {
			return err
		}
		switch args[0] {
		case "passwd":
			pw, err := readNewPassword()
			if err != nil {
				return err
			}
			if err := st.SetPassword(ctx, u.ID, pw); err != nil {
				return err
			}
			fmt.Printf("password updated for %s\n", u.Username)

		case "roles":
			if len(args) < 3 {
				return errors.New("user roles: expected a role list")
			}
			if err := st.SetRoles(ctx, u.ID, splitCSV(args[2])); err != nil {
				return err
			}
			fmt.Printf("%s now holds %s\n", u.Username, args[2])

		case "disable", "enable":
			off := args[0] == "disable"
			if err := st.SetDisabled(ctx, u.ID, off); err != nil {
				return err
			}
			fmt.Printf("%s is now %sd\n", u.Username, args[0])

		case "totp":
			sec, err := secret.NewTOTPSecret()
			if err != nil {
				return err
			}
			if err := st.EnrolTOTP(ctx, u.ID, sec); err != nil {
				return err
			}
			fmt.Printf("secret: %s\n%s\n", sec, secret.TOTPURI("panel", u.Username, sec))

		/* The way back in for an administrator who lost the phone and is
		 * the only one who could remove it from the page (1.152.1). */
		case "totp-remove":
			if !u.TOTPEnabled {
				return fmt.Errorf("%s has no second factor", u.Username)
			}
			if err := st.RemoveTOTP(ctx, u.ID); err != nil {
				return err
			}
			fmt.Printf("second factor removed for %s; it signs in with the password alone until one is set up again\n", u.Username)
		}
		return nil
	}
	return fmt.Errorf("user: unknown subcommand %q", args[0])
}

func roleCmd(ctx context.Context, st *store.Store, args []string) error {
	if len(args) >= 3 && (args[0] == "grant" || args[0] == "revoke") {
		role, patterns := args[1], args[2:]
		var err error
		if args[0] == "grant" {
			err = st.AddRoleGrants(ctx, role, patterns)
		} else {
			err = st.RemoveRoleGrants(ctx, role, patterns)
		}
		if errors.Is(err, store.ErrLastAdmin) {
			return errors.New("that would leave no account able to administer the panel")
		}
		if err != nil {
			return err
		}
		fmt.Printf("%s: %sed %s\n", role, args[0], strings.Join(patterns, " "))
		return nil
	}
	roles, err := st.ListRoles(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ROLE\tGRANTS\tDESCRIPTION")
	for _, r := range roles {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", r.Name, strings.Join(r.Grants, " "), r.Description)
	}
	return tw.Flush()
}

func auditCmd(ctx context.Context, st *store.Store, args []string) error {
	fs := flag.NewFlagSet("audit tail", flag.ExitOnError)
	n := fs.Int("n", 20, "entries to show")
	if len(args) > 0 {
		fs.Parse(args[1:])
	}
	entries, err := st.ListAudit(ctx, store.AuditQuery{Limit: *n})
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tACTOR\tACTION\tTARGET\tRESULT\tDETAIL")
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			e.TS.Format("2006-01-02 15:04:05"), e.Actor, e.Action, e.Target, e.Result, e.Detail)
	}
	return tw.Flush()
}

func findUser(ctx context.Context, st *store.Store, ref string) (*store.User, error) {
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		return st.GetUser(ctx, id)
	}
	users, err := st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range users {
		if users[i].Username == ref {
			return &users[i], nil
		}
	}
	return nil, fmt.Errorf("no such user %q", ref)
}

func readNewPassword() (string, error) {
	if !tty.IsTerminal(os.Stdin) {
		// Not a terminal: read one line, so the tool is scriptable during an
		// unattended install. Echo cannot be suppressed here, which is fine
		// when the caller is a pipe and wrong when it is a person.
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		pw := strings.TrimRight(line, "\r\n")
		if pw == "" {
			return "", fmt.Errorf("no password on standard input; run this from a terminal, " +
				"or pipe one in:\n  printf 'passphrase\\n' | panelctl user add NAME -roles admin")
		}
		return pw, err
	}

	// Length is the operator's decision; the prompt says what it does rather
	// than stating a rule that is no longer there.
	fmt.Fprintln(os.Stderr, "The password is not echoed.")

	fmt.Fprint(os.Stderr, "New password: ")
	first, err := tty.ReadPassword(os.Stdin)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, "Repeat: ")
	second, err := tty.ReadPassword(os.Stdin)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	if string(first) != string(second) {
		return "", errors.New("passwords do not match")
	}
	return string(first), nil
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "panelctl:", err)
	os.Exit(1)
}

/* trafficCmd answers "is the traffic actually being stored".
 *
 * The appliance has no sqlite binary, and should not need one to tell
 * somebody whether it is recording. The panel already has the database open; this
 * is one query and a count.
 *
 * Both tiers, because the useful failure is asymmetric: the fine tier
 * filling while the coarse one stays at zero means the rollup is not
 * running, which is a different problem from nothing being sampled at
 * all, and the two look identical from the dashboard.
 */
func trafficCmd(ctx context.Context, st *store.Store, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("traffic takes no arguments")
	}

	fine, fineNewest, err := st.TrafficTierSummary(ctx, "net_traffic")
	if err != nil {
		return err
	}
	coarse, coarseNewest, err := st.TrafficTierSummary(ctx, "net_traffic_5m")
	if err != nil {
		return err
	}

	show := func(label string, n int, newest time.Time, every string) {
		if n == 0 {
			fmt.Printf("  %-22s nothing stored\n", label)
			return
		}
		fmt.Printf("  %-22s %d rows, newest %s (%s ago), one every %s\n",
			label, n, newest.Local().Format("15:04:05"),
			time.Since(newest).Round(time.Second), every)
	}

	fmt.Println("traffic")
	show("one-minute readings", fine, fineNewest, "60s")
	show("five-minute buckets", coarse, coarseNewest, "5m")

	/* The reading that actually answers the question, said plainly rather
	 * than left for somebody to infer from two row counts. */
	switch {
	case fine == 0:
		/* Not "nothing is being sampled", which is what this said and is
		 * alarming on a panel that started twenty seconds ago -- the
		 * first reading is not due for a minute. This has no way to know
		 * the uptime, so it states the condition and lets the reader
		 * decide whether it applies. */
		fmt.Println("\n  Nothing stored yet. The first reading is written a minute after")
		fmt.Println("  panel-api starts; if it has been up longer than that, look for")
		fmt.Println("  \"traffic sample\" in /var/log/panel/panel.log.")
	case coarse == 0 && time.Since(fineNewest) < 10*time.Minute:
		fmt.Println("\n  Readings are arriving but none has been rolled up yet.")
		fmt.Println("  That is expected for the first few minutes; after that, look for")
		fmt.Println("  \"traffic rollup\" in /var/log/panel/panel.log.")
	case time.Since(fineNewest) > 5*time.Minute:
		fmt.Printf("\n  The newest reading is %s old, so sampling has stopped.\n",
			time.Since(fineNewest).Round(time.Minute))
	default:
		fmt.Println("\n  Both tiers are current.")
	}
	return nil
}

/* pairCmd is `panelctl pair code` (1.101.0; design/appliances.md, decision
 * 46): the pairing code, for a device somebody would rather not open a
 * browser on. The same code the Panels page shows: one at a time, ten
 * minutes, used once. Typed on the OTHER panel's Panels page, beside this
 * one's name. */
func pairCmd(ctx context.Context, st *store.Store, dbDir string, c *conf.Conf, args []string) error {
	if len(args) == 0 || args[0] != "code" {
		return errors.New("pair: expected `pair code`")
	}
	code, err := fleet.NewCode()
	if err != nil {
		return err
	}
	who := os.Getenv("SUDO_USER")
	if who == "" {
		who = "console"
	}
	exp, err := st.PutCode(ctx, code, who, time.Now())
	if err != nil {
		return err
	}
	st.Audit(ctx, store.AuditEntry{Actor: who, Action: "core.fleet.code", Result: store.ResultOK,
		Detail: "a pairing code, from panelctl, valid ten minutes"})
	name, _ := os.Hostname()
	fmt.Printf("Pairing code: %s\n", fleet.Format(code))
	fmt.Printf("Valid until %s, and once.\n", exp.Format("15:04"))
	dir := c.Str("fleet_dir", filepath.Join(dbDir, "fleet"))
	if b, err := os.ReadFile(filepath.Join(dir, "identity.crt")); err == nil {
		if blk, _ := pem.Decode(b); blk != nil {
			if cert, err := x509.ParseCertificate(blk.Bytes); err == nil {
				fmt.Printf("On the other panel's Panels page, choose %s (%s) and type the code.\n",
					name, fleet.Short(fleet.Fingerprint(cert)))
				return nil
			}
		}
	}
	fmt.Printf("On the other panel's Panels page, choose %s and type the code.\n", name)
	return nil
}
