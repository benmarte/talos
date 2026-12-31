package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/dashboard"
	"github.com/benmarte/talos/internal/edge"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/tunnel"
)

const accessUsage = `usage: talos access setup https://NAME[:PORT] --admin NAME [--password-stdin]
       talos access status
       talos access url https://NAME[:PORT] | off
       talos access add NAME --projects all|PROJECT[,PROJECT] [--email ADDRESS]
       talos access add NAME --role admin [--email ADDRESS]
       talos access projects NAME all|PROJECT[,PROJECT]
       talos access role NAME viewer|admin
       talos access email NAME ADDRESS|none
       talos access disable | enable | signout | remove NAME
       talos access reset NAME [--keep-2fa]
       talos access public on | off | list
       talos access public allow PROJECT [--name TEXT] [--stages] | deny PROJECT
       talos access trust cloudflare --team TEAM --aud TAG [--certs-url URL] [--optional]
       talos access trust issuer https://ISSUER --aud TEXT --certs-url URL --header NAME [--optional]
       talos access trust off
       talos access client-header NAME | off
       talos access migrate [--url https://NAME] | --switch | --finish | --back

The dashboard always listens on 127.0.0.1 only, on one port. These commands say
which one name a tunnel or proxy may bring people in under, who they are, and
what everybody may see. Without them only this machine opens the dashboard.
Nothing is public until public is on and a project is allowed. Changes work at
once, without a restart. A project's own files have no say in any of this.`

// askPassword is replaced in tests.
var askPassword = terminalPassword

func runAccess(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// An agent of a run must not give itself or anybody else a way in.
	if !operatorContext() {
		fmt.Fprintln(stderr, "access: operator context required")
		return 1
	}
	home := os.Getenv("TALOS_HOME")
	if home == "" && os.Getenv("HOME") != "" {
		home = filepath.Join(os.Getenv("HOME"), ".talos")
	}
	if !filepath.IsAbs(home) {
		fmt.Fprintln(stderr, "access: no absolute home directory")
		return 1
	}
	c := accessCommand{store: access.Open(filepath.Clean(home)), home: filepath.Clean(home), in: stdin, out: stdout, err: stderr}
	if len(args) == 0 {
		fmt.Fprintln(stderr, accessUsage)
		return 2
	}
	if args[0] == "migrate" {
		return tunnel.Migrate(ctx, args[1:], os.Getenv("HOME"), c.home, stdout, stderr)
	}
	err := c.run(ctx, args[0], args[1:])
	if errors.Is(err, errAccessUsage) {
		fmt.Fprintln(stderr, accessUsage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "access:", strings.TrimPrefix(err.Error(), "access: "))
		return 1
	}
	return 0
}

var errAccessUsage = errors.New("usage")

type accessCommand struct {
	store    *access.Store
	home     string
	in       io.Reader
	out, err io.Writer
}

func (c *accessCommand) say(format string, a ...any) { fmt.Fprintf(c.out, format+"\n", a...) }

// account changes one account by name.
func (c *accessCommand) account(name string, change func(*access.State, *access.User) error) error {
	return c.store.Update(func(s *access.State) error {
		u := s.Find(name)
		if u == nil {
			return errors.New("there is no account with that name")
		}
		return change(s, u)
	})
}

func (c *accessCommand) code(name, code string) {
	c.say("One-time code for %s, valid for a day and shown only now:\n  %s", name, code)
	if s, err := c.store.State(); err == nil && s.Config.URL != "" {
		// After the #: browsers keep that part to themselves.
		c.say("Or this link:\n  %s/enroll#%s", s.Config.URL, url.Values{"name": {name}, "code": {code}}.Encode())
	}
}

func parseFlags(name string, args []string, names int, set func(*flag.FlagSet)) ([]string, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	set(flags)
	var words []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, errAccessUsage
		}
		if flags.NArg() == 0 {
			break
		}
		words, args = append(words, flags.Arg(0)), flags.Args()[1:]
	}
	if len(words) != names {
		return nil, errAccessUsage
	}
	return words, nil
}

func (c *accessCommand) run(ctx context.Context, verb string, args []string) error {
	now := time.Now()
	switch verb {
	case "setup":
		var admin string
		var fromStdin bool
		words, err := parseFlags(verb, args, 1, func(f *flag.FlagSet) {
			f.StringVar(&admin, "admin", "", "")
			f.BoolVar(&fromStdin, "password-stdin", false, "")
		})
		if err != nil {
			return err
		}
		return c.setup(ctx, words[0], admin, fromStdin)
	case "status":
		if len(args) != 0 {
			return errAccessUsage
		}
		return c.status()
	case "url":
		if len(args) != 1 {
			return errAccessUsage
		}
		if args[0] == "off" {
			if err := c.store.Update(func(s *access.State) error { s.Close(); return nil }); err != nil {
				return err
			}
			c.say("The dashboard answers this machine only. Everybody else is signed out, public pages and trusted sign-in are off, and the accounts are kept.")
			return nil
		}
		at, err := access.ParseOrigin(args[0])
		if err != nil {
			return err
		}
		old := ""
		if err := c.store.Update(func(s *access.State) error {
			if old = s.Config.URL; old == "" && len(s.Users) == 0 {
				return errors.New("run talos access setup first")
			}
			s.Config.URL = at.URL
			if old != at.URL {
				s.Sessions = nil
			}
			return nil
		}); err != nil {
			return err
		}
		c.say("The dashboard's address is %s.", at.URL)
		if old != "" && old != at.URL {
			c.say("Passkeys belong to the name they were made for: people sign in with their password and add new ones.")
		}
		return nil
	case "add":
		role, email, projects := "viewer", "", ""
		words, err := parseFlags(verb, args, 1, func(f *flag.FlagSet) {
			f.StringVar(&role, "role", role, "")
			f.StringVar(&projects, "projects", "", "")
			f.StringVar(&email, "email", "", "")
		})
		if err != nil {
			return err
		}
		if role == "admin" && projects == "" {
			projects = "all"
		}
		every, given, err := c.projects(projects)
		if err != nil {
			return err
		}
		var code, name string
		if err := c.store.Update(func(s *access.State) error {
			u, err := s.Add(words[0], email, access.Role(role), now)
			if err != nil {
				return err
			}
			if err := s.SetProjects(u, every, given); err != nil {
				return err
			}
			name, code = u.Name, s.NewInvite(u, now)
			return nil
		}); err != nil {
			return err
		}
		c.store.Note("account-added", name, "this machine", "")
		c.say("Added %s as %s.", name, role)
		c.code(name, code)
		return nil
	case "projects":
		if len(args) != 2 {
			return errAccessUsage
		}
		every, given, err := c.projects(args[1])
		if err != nil {
			return err
		}
		if err := c.account(args[0], func(s *access.State, u *access.User) error {
			if u.Role == access.Admin {
				return errors.New("an admin sees every project; make the account a viewer first")
			}
			return s.SetProjects(u, every, given)
		}); err != nil {
			return err
		}
		c.store.Note("projects-changed", access.Name(args[0]), "this machine", "")
		c.say("Changed. %s has to sign in again. An open one-time code for them does not work any more.", access.Name(args[0]))
		return nil
	case "role", "email":
		if len(args) != 2 {
			return errAccessUsage
		}
		if err := c.account(args[0], func(s *access.State, u *access.User) error {
			if verb == "role" {
				return s.SetRole(u, access.Role(args[1]))
			}
			if args[1] == "none" {
				args[1] = ""
			}
			return s.SetEmail(u, args[1])
		}); err != nil {
			return err
		}
		c.store.Note(verb+"-changed", access.Name(args[0]), "this machine", "")
		c.say("Changed. %s has to sign in again.", access.Name(args[0]))
		return nil
	case "disable", "enable", "signout", "remove":
		if len(args) != 1 {
			return errAccessUsage
		}
		if err := c.account(args[0], func(s *access.State, u *access.User) error {
			switch verb {
			case "remove":
				return s.Remove(u)
			case "signout":
				s.SignOut(u)
				return nil
			}
			return s.SetDisabled(u, verb == "disable")
		}); err != nil {
			return err
		}
		c.store.Note(verb, access.Name(args[0]), "this machine", "")
		c.say("%s: done. Every browser of this account is signed out.", access.Name(args[0]))
		return nil
	case "reset":
		keep := false
		words, err := parseFlags(verb, args, 1, func(f *flag.FlagSet) { f.BoolVar(&keep, "keep-2fa", false, "") })
		if err != nil {
			return err
		}
		var code, name string
		if err := c.account(words[0], func(s *access.State, u *access.User) error {
			name, code = u.Name, s.Reset(u, keep, now)
			return nil
		}); err != nil {
			return err
		}
		c.store.Note("reset", name, "this machine", "")
		if keep {
			c.say("The password of %s is gone. The authenticator app and passkeys still work.", name)
		} else {
			c.say("The password, the authenticator app and the passkeys of %s are gone.", name)
		}
		c.code(name, code)
		return nil
	case "public":
		return c.public(args)
	case "trust":
		return c.trust(args)
	case "client-header":
		if len(args) != 1 {
			return errAccessUsage
		}
		name := args[0]
		if name == "off" {
			name = ""
		}
		if err := c.store.Update(func(s *access.State) error { s.Config.ClientHeader = name; return nil }); err != nil {
			return err
		}
		if name == "" {
			c.say("Sign-in attempts are counted by account only.")
		} else {
			c.say("Sign-in attempts are also counted by the address in %s. Your proxy must set that header itself and drop it from what visitors send.", name)
		}
		return nil
	}
	return errAccessUsage
}

func (c *accessCommand) setup(ctx context.Context, address, admin string, fromStdin bool) error {
	at, err := access.ParseOrigin(address)
	if err != nil {
		return err
	}
	state, err := c.store.State()
	if err != nil {
		return err
	}
	if state.Config.URL != "" && state.Config.URL != at.URL {
		return fmt.Errorf("the dashboard already has the address %s; change it with talos access url", state.Config.URL)
	}
	if admin = access.Name(admin); admin == "" {
		return errors.New("name the first admin: --admin NAME")
	}
	if u := state.Find(admin); u != nil {
		return errors.New("that account exists already; talos access reset " + u.Name + " gives it a new password")
	}
	// Refuse a bad name before asking for a password.
	if _, err := state.Copy().Add(admin, "", access.Admin, time.Now()); err != nil {
		return err
	}
	var password string
	if fromStdin {
		line, err := bufio.NewReader(io.LimitReader(c.in, 1024)).ReadString('\n')
		if err != nil && err != io.EOF {
			return errors.New("no password on standard input")
		}
		password = strings.TrimRight(line, "\r\n")
	} else if password, err = askPassword(ctx, c.err, "Password for "+admin+" (at least 12 characters): "); err != nil {
		return err
	} else if again, err := askPassword(ctx, c.err, "The same again: "); err != nil {
		return err
	} else if again != password {
		return errors.New("the two passwords are not the same; nothing was changed")
	}
	if err := c.store.Update(func(s *access.State) error {
		u, err := s.Add(admin, "", access.Admin, time.Now())
		if err != nil {
			return err
		}
		if err := s.SetPassword(u, password); err != nil {
			return err
		}
		s.Config.URL = at.URL
		return nil
	}); err != nil {
		return err
	}
	c.store.Note("setup", admin, "this machine", "")
	port, _, err := edge.Local(filepath.Join(c.home, "talos.pipeline.json"))
	if err != nil {
		port = edge.EditorPort
	}
	c.say("The dashboard now also answers at %s, and only with a sign-in. %s is an admin. Nothing is public.", at.URL, admin)
	if !at.Secure {
		c.say("That name never leaves this machine. Open it in a browser here while talos ui runs.")
		return nil
	}
	c.say("Point your tunnel or proxy at http://127.0.0.1:%d. It must use https outside and pass the Host on unchanged.\nDo not forward the port of your router, and do not listen on another address: the dashboard refuses every other name.\nCheck with talos tunnel verify. Then sign in and add a passkey or an authenticator app under Your account.", port)
	if state.Config.Trusted == nil {
		c.say("With Cloudflare Access or another sign-in in front, see talos access trust.")
	}
	if raw, err := os.ReadFile(filepath.Join(c.home, "talos.pipeline.json")); err == nil {
		if section, err := edge.Dashboard(raw); err == nil && section.Has("remote") {
			c.say("dashboard.remote still opens the older second port, as before. talos access migrate moves it to this one.")
		}
	}
	return nil
}

// projects reads a list of registered projects, or all.
func (c *accessCommand) projects(text string) (every bool, given []access.Project, err error) {
	if text == "all" {
		return true, nil, nil
	}
	if text == "" {
		return false, nil, errors.New("say which projects a viewer may see: --projects all, or their names with commas")
	}
	entries, err := projectmap.MissionEntries(c.home)
	if err != nil {
		return false, nil, err
	}
	given, err = dashboard.Projects(entries, strings.Split(text, ","))
	return false, given, err
}

func (c *accessCommand) public(args []string) error {
	if len(args) == 0 {
		return errAccessUsage
	}
	entries, listErr := projectmap.MissionEntries(c.home)
	switch args[0] {
	case "on", "off":
		if len(args) != 1 {
			return errAccessUsage
		}
		on := args[0] == "on"
		shown := 0
		if err := c.store.Update(func(s *access.State) error {
			if on && s.Config.URL == "" {
				return errors.New("the dashboard has no address yet; run talos access setup first")
			}
			s.Config.Public.Enabled = on
			for _, p := range s.Config.Public.Projects {
				if entries[p.Slug].Root == p.Root {
					shown++
				}
			}
			return nil
		}); err != nil {
			return err
		}
		c.store.Note("public-"+args[0], "", "this machine", "")
		if !on {
			c.say("Nothing is public. The list of allowed projects is kept.")
		} else if shown == 0 {
			c.say("Public is on, but no project is allowed yet, so visitors see only the sign-in. talos access public allow PROJECT")
		} else {
			c.say("Everybody with the address now sees progress figures of %d allowed project(s), without signing in.", shown)
		}
		return nil
	case "list":
		s, err := c.store.State()
		if err != nil {
			return err
		}
		c.say("public: %s", map[bool]string{true: "on", false: "off"}[s.Config.Public.Enabled])
		for _, p := range s.Config.Public.Projects {
			note := ""
			if entry, there := entries[p.Slug]; !there {
				note = "  (not in the project list: not shown)"
			} else if entry.Root != p.Root {
				note = "  (allowed for another folder: not shown)"
			}
			c.say("  %s  shown as %q, %s%s", p.Slug, p.Label(), map[bool]string{true: "with its stages", false: "summary only"}[p.Stages], note)
		}
		return nil
	case "allow", "deny":
		name := ""
		stages := false
		words, err := parseFlags("public", args[1:], 1, func(f *flag.FlagSet) {
			f.StringVar(&name, "name", "", "")
			f.BoolVar(&stages, "stages", false, "")
		})
		if err != nil {
			return err
		}
		if listErr != nil {
			return listErr
		}
		slug, on, level := words[0], args[0] == "allow", dashboard.Private
		if on {
			level = dashboard.Summary
			if stages {
				level = dashboard.Stages
			}
		}
		enabled := false
		if err := c.store.Update(func(s *access.State) error {
			enabled = s.Config.Public.Enabled
			return dashboard.SetPublic(s, slug, name, entries[slug].Root, level)
		}); err != nil {
			return err
		}
		c.store.Note("project-"+args[0], "", "this machine", "")
		if on && !enabled {
			c.say("%s is allowed. Public is off, so nobody sees it yet: talos access public on", slug)
		} else if on {
			c.say("Everybody with the address now sees whether %s is at work and its merges%s.", slug, map[bool]string{true: ", and how far its changes are"}[stages])
		} else {
			c.say("%s is private.", slug)
		}
		return nil
	}
	return errAccessUsage
}

func (c *accessCommand) trust(args []string) error {
	if len(args) == 1 && args[0] == "off" {
		if err := c.store.Update(func(s *access.State) error { s.Config.Trusted = nil; return nil }); err != nil {
			return err
		}
		c.say("No other service signs people in. They use the password or a passkey of their account here.")
		return nil
	}
	if len(args) == 0 {
		return errAccessUsage
	}
	t := access.Trusted{Only: true}
	optional := false
	count := map[string]int{"cloudflare": 0, "issuer": 1}
	names, known := count[args[0]]
	if !known {
		return errAccessUsage
	}
	words, err := parseFlags("trust", args[1:], names, func(f *flag.FlagSet) {
		f.StringVar(&t.Team, "team", "", "")
		f.StringVar(&t.Audience, "aud", "", "")
		f.StringVar(&t.CertsURL, "certs-url", "", "")
		f.StringVar(&t.AssertionHeader, "header", "", "")
		f.BoolVar(&optional, "optional", false, "")
	})
	if err != nil {
		return err
	}
	if names == 1 {
		t.Issuer = words[0]
	}
	if (args[0] == "cloudflare") != (t.Team != "") {
		return errAccessUsage
	}
	t.Only = !optional
	if err := dashboard.CheckTrusted(&t); err != nil {
		return err
	}
	if err := c.store.Update(func(s *access.State) error {
		if s.Config.URL == "" {
			return errors.New("the dashboard has no address yet; run talos access setup first")
		}
		s.Config.Trusted = &t
		return nil
	}); err != nil {
		return err
	}
	c.store.Note("trust-changed", "", "this machine", "")
	if t.Only {
		c.say("Every request now needs that service's signed word, public pages too. Its email has to belong to an account: talos access add NAME --email ADDRESS.")
	} else {
		c.say("That service can sign people in by the email of their account. Everybody else signs in here.")
	}
	return nil
}

func (c *accessCommand) status() error {
	s, err := c.store.State()
	if err != nil {
		return err
	}
	if s.Config.URL == "" {
		c.say("address: none (only this machine opens the dashboard)")
	} else {
		c.say("address: %s", s.Config.URL)
	}
	switch t := s.Config.Trusted; {
	case t == nil:
		c.say("trusted sign-in: none")
	case t.Team != "":
		c.say("trusted sign-in: Cloudflare Access, team %s%s", t.Team, map[bool]string{true: ", required for everybody", false: ", optional"}[t.Only])
	default:
		c.say("trusted sign-in: %s%s", t.Issuer, map[bool]string{true: ", required for everybody", false: ", optional"}[t.Only])
	}
	if s.Config.ClientHeader != "" {
		c.say("visitor addresses: from %s", s.Config.ClientHeader)
	}
	if err := c.public([]string{"list"}); err != nil {
		return err
	}
	c.say("accounts: %d", len(s.Users))
	users := slices.Clone(s.Users)
	slices.SortFunc(users, func(a, b access.User) int { return strings.Compare(a.Name, b.Name) })
	for _, u := range users {
		var ways []string
		if u.Password != "" {
			ways = append(ways, "password")
		}
		if u.TOTP != nil {
			ways = append(ways, "app code")
		}
		if n := len(u.Passkeys); n > 0 {
			ways = append(ways, fmt.Sprintf("passkeys: %d", n))
		}
		if u.Email != "" {
			ways = append(ways, "email "+u.Email)
		}
		if u.Open(time.Now()) {
			ways = append(ways, "one-time code open")
		}
		if u.Disabled {
			ways = append(ways, "DISABLED")
		}
		open := 0
		for _, one := range s.Sessions {
			if one.User == u.ID {
				open++
			}
		}
		sees := "all projects"
		if u.Role != access.Admin && !u.Every {
			sees = fmt.Sprintf("projects: %d", len(u.Projects))
		}
		c.say("  %s  %s  %s  signed in: %d  %s", u.Name, u.Role, sees, open, strings.Join(ways, ", "))
	}
	c.say("files: %s", c.store.Dir())
	return nil
}

// terminalPassword reads a line that the terminal does not show. It never comes
// from an argument or a variable, which other programs can see.
func terminalPassword(ctx context.Context, prompt io.Writer, text string) (string, error) {
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return "", errors.New("no terminal to ask for a password; use --password-stdin")
	}
	stty := func(mode string) error {
		cmd := exec.Command("/bin/stty", mode)
		cmd.Stdin = os.Stdin
		return cmd.Run()
	}
	if err := stty("-echo"); err != nil {
		return "", errors.New("cannot hide what you type here; use --password-stdin")
	}
	defer func() { stty("echo"); fmt.Fprintln(prompt) }()
	fmt.Fprint(prompt, text)
	type line struct {
		text string
		err  error
	}
	read := make(chan line, 1)
	go func() {
		// One byte at a time: what follows belongs to the next question.
		var text []byte
		one := make([]byte, 1)
		for {
			n, err := os.Stdin.Read(one)
			if n == 1 && one[0] == '\n' {
				read <- line{string(text), nil}
				return
			}
			if err != nil || len(text) > 1024 {
				read <- line{"", errors.New("no password was typed")}
				return
			}
			text = append(text, one[:n]...)
		}
	}()
	select {
	case <-ctx.Done():
		return "", errors.New("cancelled")
	case got := <-read:
		return strings.TrimSuffix(got.text, "\r"), got.err
	}
}
