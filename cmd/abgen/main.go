// abgen: one place to start, build and see your projects.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/notify"
	"github.com/abno525/abgen/internal/scan"
	"github.com/abno525/abgen/internal/service"
	"github.com/abno525/abgen/internal/settings"
	"github.com/abno525/abgen/internal/trash"
	"github.com/abno525/abgen/internal/web"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "abgen:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cmd := "" // by somebody who wants to see the panel
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	fl := flag.NewFlagSet("abgen "+cmd, flag.ExitOnError)
	p := &panel{home: home}
	fl.StringVar(&p.keys, "keys", filepath.Join(home, ".config", "abgen"), "the folder with your keys and settings.toml")
	fl.StringVar(&p.data, "data", filepath.Join(home, ".local", "share", "abgen"), "the folder for what the containers use and keep")
	fl.IntVar(&p.port, "port", 7490, "the panel's port")
	fl.StringVar(&p.ssh, "ssh", "", "ssh's settings (default: your own)")
	fl.StringVar(&p.trash, "trash", trash.Dir(home), "where deleted projects go")
	fl.StringVar(&p.cloudflare, "cloudflare", "", "another address of Cloudflare's API, for tests")
	fl.StringVar(&p.deepseek, "deepseek", "", "another address of DeepSeek's API, for tests")
	var set settings.Settings
	fl.StringVar(&set.Projects, "root", "", "the folder with your projects, in place of the one in settings.toml")
	fl.StringVar(&set.Domain, "domain", "", "new sites get an address below this one, in place of the one in settings.toml")
	fl.StringVar(&set.Links, "links", "", "the KV namespace with the links of the front page, in place of the one in settings.toml")
	fl.StringVar(&set.Catalog, "catalog", "", "the folder with the catalog, in place of the one in settings.toml")
	fl.Parse(args)
	s, first, err := settings.Read(p.file(), home)
	if err != nil {
		return err
	}
	s = settings.Settings{Projects: cmp.Or(set.Projects, s.Projects), Domain: cmp.Or(set.Domain, s.Domain), Links: cmp.Or(set.Links, s.Links), Catalog: cmp.Or(set.Catalog, s.Catalog)}
	switch cmd {
	case "", "serve":
		look := func() { notify.Browser(p.address(), "") }
		if cmd == "" && p.answers() {
			fmt.Println("abgen runs already:", p.address())
			if service.Differs(home) {
				fmt.Println("This file is another version than the installed one. To install this one: " + os.Args[0] + " install")
			}
			look()
			return nil
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p.port))
		if errors.Is(err, syscall.EADDRINUSE) {
			return fmt.Errorf("port %d is taken by another program, or by another abgen. Choose another one with -port", p.port)
		} else if err != nil {
			return err
		}
		if err := p.start(ctx, s, first); err != nil {
			return err
		}
		go func() {
			<-ctx.Done()
			p.end()
			os.Exit(0)
		}()
		fmt.Println("abgen:", p.address())
		if cmd == "" {
			fmt.Println("It ends with Ctrl+C or with this window. Projects that are open go on.")
			go look()
		}
		return web.Serve(l, p)
	case "install":
		return service.Install(home)
	case "uninstall":
		return service.Uninstall(home)
	case "list":
		own, err := p.place(s.Projects, false)
		if err != nil {
			return err
		}
		store, err := catalog.Open(p.catalog(s, own))
		if err != nil {
			return err
		}
		projects, err := store.List()
		if err != nil {
			return err
		}
		r := scan.All(context.Background(), s.Projects, projects, http.DefaultClient)
		print(r.Entries)
		if r.Note != "" {
			fmt.Println("\n" + r.Note)
		}
		return nil
	}
	return fmt.Errorf("unknown command %q: use serve, list, install or uninstall, or none to open the panel", cmd)
}

func print(entries []scan.Entry) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, e := range entries {
		status, notes := e.Project.Status, []string{}
		if e.New {
			status = "new"
		}
		if e.Project.Err != "" {
			notes = append(notes, "catalog: "+e.Project.Err)
		}
		for _, i := range e.Issues {
			notes = append(notes, i.Text)
		}
		date := "-"
		if t := e.State.LastActive; !t.IsZero() {
			date = t.Format("2006-01-02")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Project.Name, status, date, e.Project.Domain, strings.Join(notes, "; "))
	}
	w.Flush()
}
