package dashboard

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/projectmap"
)

func sameToken(sent []string, want string) bool {
	return want != "" && len(sent) == 1 && subtle.ConstantTimeCompare([]byte(sent[0]), []byte(want)) == 1
}

// device names a browser in the list of sessions, from a few fixed words. What a
// browser says about itself is not stored.
func device(r *http.Request) string {
	agent := r.UserAgent()
	pick := func(names ...[2]string) string {
		for _, one := range names {
			if strings.Contains(agent, one[0]) {
				return one[1]
			}
		}
		return ""
	}
	browser := pick([2]string{"Edg/", "Edge"}, [2]string{"OPR/", "Opera"}, [2]string{"Firefox/", "Firefox"}, [2]string{"Chrome/", "Chrome"}, [2]string{"CriOS/", "Chrome"}, [2]string{"Safari/", "Safari"})
	system := pick([2]string{"iPhone", "iPhone"}, [2]string{"iPad", "iPad"}, [2]string{"Android", "Android"}, [2]string{"Mac OS X", "Mac"}, [2]string{"Windows", "Windows"}, [2]string{"Linux", "Linux"})
	if browser == "" || system == "" {
		return "Another browser"
	}
	return browser + " on " + system
}

type done struct {
	OK     bool   `json:"ok"`
	Ticket string `json:"ticket,omitempty"`
	Next   string `json:"next,omitempty"`
}

func (d *dashboard) granted(w http.ResponseWriter, v *visit, grant *access.Grant, err error) {
	if err != nil {
		answerError(w, err)
		return
	}
	if grant.Token != "" {
		d.door.setCookie(w, v.origin, grant.Token, grant.Life)
	}
	answerJSON(w, done{OK: true, Ticket: grant.Ticket})
}

// memberRoute has the sign-in pages and what people do with their own account.
func (d *dashboard) memberRoute(w http.ResponseWriter, r *http.Request, v *visit) bool {
	people, who := d.door.people, v.who
	fine := func(err error) {
		if err != nil {
			answerError(w, err)
		} else {
			answerJSON(w, done{OK: true})
		}
	}
	switch r.URL.Path {
	case "/signin", "/enroll":
		d.signInPage(w, r, v)
	case "/signin/password":
		var in struct{ Name, Password string }
		if readJSON(w, r, &in) {
			grant, err := people.Password(in.Name, in.Password, v.client, device(r))
			d.granted(w, v, grant, err)
		}
	case "/signin/code":
		var in struct{ Ticket, Code string }
		if readJSON(w, r, &in) {
			grant, err := people.Second(in.Ticket, in.Code, v.client)
			d.granted(w, v, grant, err)
		}
	case "/signin/passkey/ask":
		var in struct{}
		if readJSON(w, r, &in) {
			answerJSON(w, map[string]string{"challenge": people.PasskeyChallenge(), "rp": v.origin.RPID})
		}
	case "/signin/passkey":
		var in access.Asserted
		if readJSON(w, r, &in) {
			grant, err := people.PasskeySignIn(&in, v.origin, v.client, device(r))
			d.granted(w, v, grant, err)
		}
	case "/signin/enroll":
		var in struct{ Name, Code, Password string }
		if readJSON(w, r, &in) {
			grant, err := people.Enroll(in.Name, in.Code, in.Password, v.client, device(r))
			d.granted(w, v, grant, err)
		}
	case "/account":
		d.accountPage(w, r, v)
	case "/signout":
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !sameToken(r.PostForm["csrf_token"], who.CSRF) {
			refuse(w, http.StatusForbidden)
			break
		}
		if err := people.SignOut(who); err != nil {
			refuse(w, http.StatusServiceUnavailable)
			break
		}
		d.door.setCookie(w, v.origin, "", 0)
		w.Header().Set("Location", "/signin")
		if v.claim != nil && v.state.Config.Trusted != nil && v.state.Config.Trusted.Team != "" {
			// Cloudflare signed this person in, so it has to sign them out.
			w.Header().Set("Location", "/cdn-cgi/access/logout")
		}
		w.WriteHeader(http.StatusSeeOther)
	case "/account/confirm":
		var in struct{ Password, Code string }
		if readJSON(w, r, &in) {
			fine(people.Confirm(who, in.Password, in.Code, v.client))
		}
	case "/account/confirm/passkey":
		var in access.Asserted
		if readJSON(w, r, &in) {
			fine(people.ConfirmPasskey(who, &in, v.origin))
		}
	case "/account/password":
		var in struct{ Password string }
		if readJSON(w, r, &in) {
			grant, err := people.ChangePassword(who, in.Password, device(r))
			d.granted(w, v, grant, err)
		}
	case "/account/totp/new":
		var in struct{}
		if readJSON(w, r, &in) {
			secret, link, err := people.NewTOTP(who, v.origin)
			if err != nil {
				answerError(w, err)
				break
			}
			answerJSON(w, map[string]any{"ok": true, "secret": secret, "link": link})
		}
	case "/account/totp/on":
		var in struct{ Secret, Code string }
		if readJSON(w, r, &in) {
			codes, err := people.ConfirmTOTP(who, in.Secret, in.Code)
			if err != nil {
				answerError(w, err)
				break
			}
			answerJSON(w, map[string]any{"ok": true, "codes": codes})
		}
	case "/account/totp/off":
		var in struct{}
		if readJSON(w, r, &in) {
			fine(people.DropTOTP(who))
		}
	case "/account/passkey/new":
		var in struct{}
		if readJSON(w, r, &in) {
			ask, err := people.BeginPasskey(who, v.origin)
			if err != nil {
				answerError(w, err)
				break
			}
			answerJSON(w, ask)
		}
	case "/account/passkey/add":
		var in access.Created
		if readJSON(w, r, &in) {
			fine(people.AddPasskey(who, &in, v.origin))
		}
	case "/account/passkey/drop":
		var in struct{ ID string }
		if readJSON(w, r, &in) {
			fine(people.DropPasskey(who, in.ID))
		}
	case "/account/signout-others":
		var in struct{}
		if readJSON(w, r, &in) {
			fine(people.SignOutOthers(who))
		}
	default:
		return false
	}
	return true
}

// by names who changed something, for the private record.
func (d *dashboard) by(r *http.Request) string {
	if v := visitOf(r); v != nil && v.who != nil {
		return v.who.Name
	}
	return "this machine"
}

// peopleRoute has the page Access: accounts and what is public. The local
// operator uses it as well as an admin; both come through a check of their own.
func (d *dashboard) peopleRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path != "/access" && !strings.HasPrefix(path, "/access/") {
		return false
	}
	switch {
	case path == "/access":
		d.accessPage(w, r)
		return true
	case path == "/access/preview" || strings.HasPrefix(path, "/access/preview/"):
		d.previewPage(w, r)
		return true
	}
	if !d.allowControl(w, r) {
		return true
	}
	// Who may get in and what the public sees need a person at the keyboard, not
	// only a browser that is still signed in.
	if v := visitOf(r); v != nil && !v.who.Proved {
		answerError(w, access.ErrUnproved)
		return true
	}
	var in struct {
		ID, Name, Email, Role, Slug, Label, Level string
		On, All                                   bool
		Projects                                  []string
	}
	if !readJSON(w, r, &in) {
		return true
	}
	store, now := d.door.store, d.now()
	var given []access.Project
	if path == "/access/user/projects" || path == "/access/user/add" && in.Role != string(access.Admin) {
		if !in.All {
			entries, err := projectmap.MissionEntries(d.runs.Home)
			if err == nil {
				given, err = Projects(entries, in.Projects)
			}
			if err != nil {
				answerError(w, err)
				return true
			}
		}
	}
	code, note, subject := "", "", ""
	err := store.Update(func(s *access.State) error {
		if s.Config.URL == "" {
			return access.Problem("run talos access setup on the machine first")
		}
		var u *access.User
		for i := range s.Users {
			if s.Users[i].ID == in.ID && in.ID != "" {
				u = &s.Users[i]
				subject = u.Name
			}
		}
		if u == nil && strings.HasPrefix(path, "/access/user/") && path != "/access/user/add" {
			return access.Problem("that account is not there any more; reload")
		}
		switch path {
		case "/access/user/add":
			made, err := s.Add(in.Name, in.Email, access.Role(in.Role), now)
			if err != nil {
				return err
			}
			subject, note = made.Name, "account-added"
			if err := s.SetProjects(made, in.All || made.Role == access.Admin, given); err != nil {
				return err
			}
			code = s.NewInvite(made, now)
		case "/access/user/code":
			// For an admin who can sign in, that is for the person at the machine: a
			// browser that is left open must not turn into somebody else's account.
			if u.Ready() && u.Role == access.Admin {
				return access.Problem("this admin can sign in already; run talos access reset " + u.Name + " on the machine if the password is lost")
			}
			if u.Disabled {
				return access.Problem("enable the account first")
			}
			note = "link-renewed"
			code = s.Reset(u, false, now)
		case "/access/user/projects":
			if u.Role == access.Admin {
				return access.Problem("an admin sees every project")
			}
			note = "projects-changed"
			return s.SetProjects(u, in.All, given)
		case "/access/user/role":
			note = "role-" + in.Role
			return s.SetRole(u, access.Role(in.Role))
		case "/access/user/email":
			note = "email-changed"
			return s.SetEmail(u, in.Email)
		case "/access/user/disable":
			note = map[bool]string{true: "disabled", false: "enabled"}[in.On]
			return s.SetDisabled(u, in.On)
		case "/access/user/signout":
			note = "signed-out-everywhere"
			s.SignOut(u)
		case "/access/user/remove":
			note = "account-removed"
			return s.Remove(u)
		case "/access/public":
			note = map[bool]string{true: "public-on", false: "public-off"}[in.On]
			s.Config.Public.Enabled = in.On
		case "/access/project":
			note = "project-" + in.Level
			return d.setPublic(s, in.Slug, in.Label, in.Level)
		default:
			return access.Problem("unknown request")
		}
		return nil
	})
	if err != nil {
		answerError(w, err)
		return true
	}
	store.Note(note, subject, d.by(r), "")
	out := map[string]any{"ok": true}
	if code != "" {
		out["code"], out["name"] = code, subject
		if state, err := store.State(); err == nil {
			out["address"] = state.Config.URL + "/enroll"
		}
	}
	answerJSON(w, out)
	return true
}
