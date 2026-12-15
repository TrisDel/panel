package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"panel/internal/apps"
	"panel/internal/certify"
)

/* certifyCmd is `panelctl certify <app> [-o file]` (1.109.0; decision 73):
 * the app run as its unit would run it, looked at, and a report written
 * -- to be sent in and shipped with the release, so the app is offered on
 * this kind of machine. Needs no configuration and no database; needs
 * root and podman, and the app's ports free. */
func certifyCmd(args []string) error {
	fs := flag.NewFlagSet("certify", flag.ContinueOnError)
	out := fs.String("o", "", "where to write the report (default ./<app>-<arch>.json)")
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if id == "" && fs.NArg() > 0 {
		id = fs.Arg(0)
	}
	a, ok := apps.Get(id)
	if !ok {
		var ids []string
		for _, x := range apps.All() {
			ids = append(ids, x.ID)
		}
		return fmt.Errorf("certify: name an app: %s", strings.Join(ids, ", "))
	}
	if os.Geteuid() != 0 {
		return certify.ErrNotRoot
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Printf("certifying %s %s: it runs here for a few minutes as nobody, in folders under /srv that are removed after\n",
		a.Name, a.Version)
	rep, err := certify.Run(ctx, a, certify.Config{Panel: version, Logf: func(f string, v ...any) {
		fmt.Printf("  "+f+"\n", v...)
	}})
	if err != nil {
		return err
	}
	path := *out
	if path == "" {
		path = a.ID + "-" + rep.Arch + ".json"
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if !rep.Passed {
		fmt.Printf("%s did NOT pass on %s; the report is %s\n", a.Name, rep.Arch, path)
		return errors.New("certify: not passed")
	}
	fmt.Printf("%s passed on %s; send %s to be shipped with the release\n", a.Name, rep.Arch, path)
	return nil
}
