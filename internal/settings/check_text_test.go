package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The page's script replaces an editor's text by the answer's unless it is null.
func TestCheckAnswersNoTextForADraftItCannotMake(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet"}}`, "")
	text := `{oops`
	for _, one := range []struct {
		name   string
		change Change
		want   string
	}{
		{"rename", Change{Op: "rename", Key: "agents.absent", To: "agents.effort"}, `"text":null`},
		{"typed", Change{Op: "replace", Text: &text}, `"text":"{oops"`},
	} {
		out, err := f.store.Check(context.Background(), SaveRequest{Files: []FileDraft{f.draft("global", one.change)}})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(out)
		if err != nil || !strings.Contains(string(body), one.want) || len(out.Problems) == 0 {
			t.Errorf("%s: %v, %s", one.name, err, body)
		}
	}
}

func TestFleetFilesNameTheUserFileAndItsProblems(t *testing.T) {
	f := setup(t, `{"agents": {"model": "sonnet"}, "notifications": {"slack": {"webhook": "env:NOT_SET_HERE"}}}`, "")
	env := []string{"HOME=" + f.home, "PATH=/usr/bin:/bin"}
	files, problems := f.store.FleetFiles(context.Background(), env)
	if len(problems) != 0 || !strings.Contains(files, `"global": {"path": `+dumps(f.global)) || !strings.Contains(files, digest([]byte(load(t, f.global)))) {
		t.Errorf("files %s, problems %q", files, problems)
	}
	if page := f.renderPage(PageOptions{Writable: true}); strings.Contains(page, "env:NOT_SET_HERE (") || !strings.Contains(page, `<td>env:NOT_SET_HERE</td>`) {
		t.Error("the resolved table does not show the reference as the file holds it")
	}
	put(t, f.global, `{"token": "literal-notice"`, 0o600)
	files, problems = f.store.FleetFiles(context.Background(), env)
	if files != "{}" || len(problems) != 1 || !strings.Contains(problems[0], "unreadable") || strings.Contains(problems[0], "literal-notice") {
		t.Errorf("broken file: files %s, problems %q", files, problems)
	}
}

func TestProfileCardWithAnEmptyModel(t *testing.T) {
	f := setup(t, `{"agents": {"model": "", "profile": "own", "profiles": {"own": {"runner": "claude"}}}}`, "")
	page := f.renderPage(PageOptions{Writable: true})
	_, card, _ := strings.Cut(page, `<div class="mc-model" data-field="model">`)
	card, _, _ = strings.Cut(card, `</div>`)
	if !strings.HasSuffix(card, `<b>session default</b>`) {
		t.Errorf("the model of the card reads %s", card)
	}
}
