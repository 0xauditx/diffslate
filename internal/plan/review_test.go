package plan

import (
	"bytes"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/0xauditx/diffslate/internal/edit"
	"github.com/0xauditx/diffslate/internal/model"
)

type changes map[string][2]string

func review(t *testing.T, files changes, focus string) *model.PlanSnapshot {
	t.Helper()
	files["go.mod"] = [2]string{"module example.org/m\n", "module example.org/m\n"}
	state := func(data string) model.TreeState {
		if data == "" {
			return model.TreeState{}
		}
		b := []byte(data)
		return model.TreeState{Exists: true, Kind: model.Regular, Mode: 0100644, SHA256: model.Hash(b), BlobHash: model.Hash(b), Content: b}
	}
	s := &model.Snapshot{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		a, b := state(files[name][0]), state(files[name][1])
		f := model.FileState{Path: name, Head: a, Index: a, Worktree: b, Unstaged: !a.Equal(b), Status: model.Unstaged}
		if !f.Unstaged {
			f.Status = model.Unchanged
		}
		s.Files = append(s.Files, f)
	}
	p, err := AnalyzeFocus(s, focus)
	if err != nil {
		t.Fatal(err)
	}
	// Conservation applies to the union of visible and folded atoms.
	for _, f := range s.Files {
		var got []model.Edit
		for _, c := range allGroups(p.Report) {
			for _, a := range c.Atoms {
				if a.Path == f.Path {
					got = append(got, a.Edits...)
				}
			}
		}
		slices.SortFunc(got, order)
		want := edit.DiffLines(f.Head.Content, f.Worktree.Content)
		if !slices.EqualFunc(got, want, edit.Equal) {
			t.Fatalf("%s: edits lost or duplicated", f.Path)
		}
	}
	return p
}

func bySymbol(t *testing.T, p *model.PlanSnapshot, name string) model.Cluster {
	t.Helper()
	for _, c := range p.Report.Clusters {
		for _, sym := range c.Symbols {
			if sym.Name == name {
				return c
			}
		}
	}
	t.Fatalf("missing %s in %+v", name, p.Report.Clusters)
	return model.Cluster{}
}

func TestNeutralSizeFocusAndDeterminism(t *testing.T) {
	files := changes{
		"price.go": {"package p\nfunc Price()int{\n x:=1\n x++\n return x\n}\n", "package p\nfunc Price()int{\n x:=2\n x--\n return x+2\n}\n"},
		"cache.go": {"package p\nfunc Cache(){\n" + strings.Repeat("println(1)\n", 400) + "}\n", "package p\nfunc Cache(){\n" + strings.Repeat("println(2)\n", 400) + "}\n"},
	}
	for _, focus := range []string{"", "Price", "price.go"} {
		p := review(t, files, focus)
		if len(p.Report.Clusters) != 2 {
			t.Fatal("unrelated changes merged")
		}
		for _, c := range p.Report.Clusters {
			want := ""
			if focus != "" {
				want = "Outside Focus"
				if c.Atoms[0].Path == "price.go" {
					want = "Focused"
				}
			}
			if c.Kind != "Standalone" || c.Focus != want || len(c.ID) != 6 {
				t.Fatal(c.Kind, c.Focus, c.ID)
			}
		}
		slices.Reverse(p.Snapshot.Files)
		q, err := AnalyzeFocus(&p.Snapshot, focus)
		if err != nil || q.ID != p.ID {
			t.Fatal("nondeterministic", err)
		}
	}
}

func TestBodyOnlyHub(t *testing.T) {
	f := changes{"logger/log.go": {"package logger\nfunc Info(){println(1)}", "package logger\nfunc Info(){println(2)}"}}
	for _, name := range []string{"Bill", "Ship"} {
		pre := "package p\nimport \"example.org/m/logger\"\nfunc " + name + "()int{logger.Info();return "
		f[name+".go"] = [2]string{pre + "1}", pre + "2}"}
	}
	p := review(t, f, "")
	if len(p.Report.Clusters) != 3 {
		t.Fatal("body-only hub merged callers")
	}
	for _, c := range p.Report.Clusters {
		if len(c.Evidence) > 0 || c.UnresolvedCount != 0 {
			t.Fatal(c)
		}
	}
}

func TestBoundMethodsEmbeddedFieldAndInterface(t *testing.T) {
	const prefix = "package p\nimport \"example.org/m/api\"\ntype service struct{client api.Client}\ntype embedded struct{*api.Client}\ntype I interface{Do(int)}\n"
	files := changes{
		"api/api.go": {"package api\ntype Client struct{}\nfunc(*Client) Do(x int){println(1)}", "package api\ntype Client struct{}\nfunc(*Client) Do(x int){println(2)}"},
		"main.go":    {prefix + "func A(s service){s.client.Do(1)}\n\nfunc B(s embedded){s.Do(1)}\n\nfunc C(s I){s.Do(1)}", prefix + "func A(s service){s.client.Do(2)}\n\nfunc B(s embedded){s.Do(2)}\n\nfunc C(s I){s.Do(2)}"},
		"other.go":   {"package p\ntype Other struct{}\nfunc(Other)Do(int){println(1)}", "package p\ntype Other struct{}\nfunc(Other)Do(int){println(2)}"},
	}
	p := review(t, files, "")
	c := bySymbol(t, p, "(*Client).Do")
	if c.Kind != "Connected" || len(c.Atoms) != 3 || bySymbol(t, p, "A").ID != c.ID || bySymbol(t, p, "B").ID != c.ID || bySymbol(t, p, "(Other).Do").ID == c.ID {
		t.Fatal(c)
	}
	dyn := bySymbol(t, p, "C")
	if dyn.ID == c.ID || dyn.UnresolvedCount == 0 {
		t.Fatal(dyn)
	}
	for _, e := range c.Evidence {
		if len(e.Symbols) != 3 || e.Symbols[1].Line == 0 || e.Symbols[2].Path != "api/api.go" {
			t.Fatal(e)
		}
	}
}

func TestDeletedCrossFileAndOffline(t *testing.T) {
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	files := changes{
		"gone.go":              {"package p\nfunc Gone(){}", "package p\n"},
		"call.go":              {"package p\nfunc Call(){Gone()}", "package p\nfunc Call(){}"},
		"off_" + other + ".go": {"package p\nfunc Gone(){}", "package p\nfunc Gone(){println(2)}"},
		"off.go":               {"//go:build never_enabled\n\npackage p\nfunc Gone(){}", "//go:build never_enabled\n\npackage p\nfunc Gone(){println(3)}"},
		"missing.go":           {"package p\nimport \"missing.invalid/ext\"\nfunc M(){ext.Gone(1)}", "package p\nimport \"missing.invalid/ext\"\nfunc M(){ext.Gone(2)}"},
	}
	p := review(t, files, "")
	c := bySymbol(t, p, "Gone")
	if len(c.Atoms) != 2 || len(c.Evidence) == 0 || c.Evidence[0].Symbols[1].Side != "Before" || p.Report.Summary.Unsupported != 2 {
		t.Fatal(c)
	}
	if m := bySymbol(t, p, "M"); m.Kind != "Standalone" || m.UnresolvedCount == 0 {
		t.Fatal(m)
	}
	if !slices.ContainsFunc(p.Report.Watch, func(w model.WatchItem) bool { return w.Reason == "removed direct call" && w.Path == "call.go" }) {
		t.Fatal(p.Report.Watch)
	}
}

func TestDataAndDirectTestEdges(t *testing.T) {
	for _, pair := range [][2]string{{"const N=1", "const N=2"}, {"var N=1", "var N=2"}, {"func N(x int){}", "func N(x any){}"}, {"type N struct{X int}", "type N struct{X int;Y int}"}} {
		use := "_ = N"
		if strings.HasPrefix(pair[0], "func") {
			use = "N(1)"
		}
		if strings.HasPrefix(pair[0], "type") {
			use = "var n N; _=n.X"
		}
		p := review(t, changes{"api.go": {"package p\n" + pair[0], "package p\n" + pair[1]}, "client.go": {"package p\nfunc use(){" + use + ";println(1)}", "package p\nfunc use(){" + use + ";println(2)}"}}, "")
		if len(p.Report.Clusters) != 1 || len(p.Report.Clusters[0].Evidence) == 0 {
			t.Fatal(pair)
		}
	}
	p := review(t, changes{"a.go": {"package p\nfunc biz(){println(1)}", "package p\nfunc biz(){println(2)}"}, "a_test.go": {"package p\nfunc TestBiz(){biz();println(1)}\n\nfunc TestOther(){println(1)}", "package p\nfunc TestBiz(){biz();println(2)}\n\nfunc TestOther(){println(2)}"}}, "")
	if len(p.Report.Clusters) != 2 || bySymbol(t, p, "biz").ID != bySymbol(t, p, "TestBiz").ID {
		t.Fatal("test pairing")
	}
}

func TestFormattingWhitelist(t *testing.T) {
	const pre = "package p\n"
	files := changes{
		"white.go": {pre + "func W(){ println(1) }", pre + "func W() {println(1)}\n"},
		"raw.go":   {pre + "const S = `a\n b`", pre + "const S = `a\n  b`"},
		"note.go":  {pre + "// x", pre + "//  x"},
		"build.go": {pre, "//go:build linux\n\n" + pre},
		"lint.go":  {pre, pre + "//nolint"},
		"embed.go": {pre + "//go:embed a\nvar X string", pre + "//go:embed b\nvar X string"},
		"doc.md":   {"a", "a "},
	}
	p := review(t, files, "")
	if len(p.Report.FoldedFormatting) != 1 || len(p.Report.Clusters) != 6 {
		t.Fatal(p.Report)
	}
	c := p.Report.FoldedFormatting[0]
	if !c.FormattingOnly || c.Atoms[0].Path != "white.go" {
		t.Fatal(c)
	}
	a, err := BuildActionPlan(p, model.Stage, []string{c.ID}, &p.Snapshot)
	if err != nil || !bytes.Equal(a.Files[0].TargetBytes, []byte(files["white.go"][1])) {
		t.Fatal(a, err)
	}
}

func TestWatchFacts(t *testing.T) {
	prefix := "package p\nimport \"testing\"\ntype fake struct{}\nfunc(fake)Skip(){}\n"
	p := review(t, changes{
		"a_test.go":                  {prefix + "func TestGone(t *testing.T){t.Fatal(1)}\nfunc TestOld(t *testing.T){println(1)}\nfunc TestKeep(t *testing.T){t.Error(1);t.Fatalf(\"x\")}\n", prefix + "func TestNew(t *testing.T){println(1)}\nfunc TestKeep(t *testing.T){t.Error(1);t.Skip();t.Skipf(\"skip\");t.SkipNow();fake{}.Skip()}\n"},
		"api.go":                     {"package p\nconst Limit=30\nfunc API(){}", "package p\nconst Limit=60\nfunc API(x int){}"},
		".github/workflows/test.yml": {"a", "b"},
		"package.json":               {"{}", "[]"},
		"Dockerfile":                 {"", "FROM scratch"},
		"go.sum":                     {"a", "b"},
		"x.ts":                       {"", "// @ts-ignore\n// @ts-expect-error\n// eslint-disable\n# noqa\n# type: ignore\n//nolint\n//go:build x"},
	}, "")
	counts := map[string]int{}
	for _, w := range p.Report.Watch {
		if w.Line < 1 || w.Before == "" || w.After == "" {
			t.Error(w)
		}
		if strings.HasPrefix(w.Reason, "added directive") {
			counts["directives"]++
		} else {
			counts[w.Reason]++
		}
		if w.Reason == "removed test" && w.Before != "TestGone" {
			t.Error(w)
		}
		if strings.HasPrefix(w.Reason, "assertions") && (w.Before != "2" || w.After != "1") {
			t.Error(w)
		}
	}
	for key, n := range map[string]int{"removed test": 1, "added test skip": 3, "assertions decreased in TestKeep": 1, "exported constant changed": 1, "exported signature changed": 1, "dependency or CI file changed": 4, "directives": 7} {
		if counts[key] != n {
			t.Errorf("%s: %v", key, counts)
		}
	}
}

func TestSharedAndUniqueImports(t *testing.T) {
	for _, shared := range []bool{true, false} {
		second := "println(3)"
		if shared {
			second = "fmt.Println(3)"
		}
		p := review(t, changes{"a.go": {"package p\n\nfunc A(){println(1)}\n\nfunc B(){println(2)}", "package p\nimport \"fmt\"\n\nfunc A(){fmt.Println(2)}\n\nfunc B(){" + second + "}"}}, "")
		c := bySymbol(t, p, "A")
		if bySymbol(t, p, "B").ID == c.ID {
			t.Fatal("collapsed")
		}
		var ids []string
		for _, group := range p.Report.Clusters {
			ids = append(ids, group.ID)
		}
		for _, op := range []model.ActionOp{model.Stage, model.Drop} {
			_, err := BuildActionPlan(p, op, []string{c.ID}, &p.Snapshot)
			if shared && (err == nil || !strings.Contains(err.Error(), "shared import")) || !shared && err != nil {
				t.Fatal(shared, op, err)
			}
			if _, err = BuildActionPlan(p, op, ids, &p.Snapshot); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestPartialGoRejection(t *testing.T) {
	for _, tc := range []struct{ a, b, reason string }{
		{"package p\nfunc A(){\nprintln(1)\n}\n", "package p\nfunc A(){if true{\nprintln(1)\n}}\n", "syntax"},
		{"package p\nvar a=1\n\nvar b=a", "package p\nvar x=1\n\nvar b=x", "binding"},
	} {
		p := review(t, changes{"x.go": {tc.a, tc.b}}, "")
		var report model.Report
		for _, e := range edit.DiffLines([]byte(tc.a), []byte(tc.b)) {
			report.Clusters = append(report.Clusters, model.Cluster{Atoms: []model.Atom{{Path: "x.go", Edits: []model.Edit{e}}}})
		}
		q, err := New(&p.Snapshot, report, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range []model.ActionOp{model.Stage, model.Drop} {
			_, err = BuildActionPlan(q, op, []string{q.Report.Clusters[0].ID}, &p.Snapshot)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatal(fmt.Sprint(op), tc.reason, err)
			}
		}
	}
}

func TestOfflineAssertionEvidence(t *testing.T) {
	const pre = "package p\nimport verify \"example.invalid/require\"\nfunc TestOffline(){"
	p := review(t, changes{"x_test.go": {pre + "verify.Equal(1,2)}", pre + "println(\"//nolint\")}"}}, "")
	c := bySymbol(t, p, "TestOffline")
	if c.UnresolvedCount == 0 || len(c.Evidence) != 0 || len(p.Report.Watch) != 1 || p.Report.Watch[0].Before != "1" || p.Report.Watch[0].After != "0" {
		t.Fatal(p.Report.Watch, c.UnresolvedCount)
	}
}

func TestReceiverIdentityAndFieldChange(t *testing.T) {
	p := review(t, changes{
		"api.go": {"package p\ntype A struct{}\nfunc(a A) Export(){}", "package p\ntype A struct{}\nfunc(a *A) Export(){}"},
		"use.go": {"package p\nfunc use(a A){a.Export();println(1)}", "package p\nfunc use(a A){a.Export();println(2)}"},
	}, "")
	if len(p.Report.Clusters) != 1 || len(p.Report.Watch) != 1 || p.Report.Watch[0].Reason != "exported signature changed" {
		t.Fatal(p.Report.Watch)
	}
}

func TestRepeatedCallStillPresent(t *testing.T) {
	p := review(t, changes{
		"a.go": {"package p\nfunc g(){}\nfunc f(){g();g()}", "package p\nfunc g(){}\nfunc f(){g()}"},
	}, "")
	if len(p.Report.Watch) > 0 {
		t.Fatal(p.Report.Watch)
	}
}

func TestIndependentSharedImportsAndDeterminism(t *testing.T) {
	for _, imp := range []string{`_ "fmt"`, `. "fmt"`, `"C"`} {
		p := review(t, changes{
			"a.go": {"package p\n\nfunc A(){println(1)}", "package p\nimport " + imp + "\n\nfunc A(){println(2)}"},
		}, "")
		if len(p.Report.Clusters) == 1 && p.Report.Clusters[0].AnalysisTier == "file-level fallback" {
			continue
		}
		if len(p.Report.SharedImports) != 1 {
			t.Fatal(imp, p.Report)
		}
	}
	p := review(t, changes{
		"a.go": {"package p\nfunc g(int){println(1)}", "package p\nfunc g(int){println(2)}"},
		"b.go": {"package p\nfunc f(){g(1)}", "package p\nfunc f(){g(2)}"},
	}, "")
	slices.Reverse(p.Snapshot.Files)
	q, err := Analyze(&p.Snapshot)
	if err != nil || q.ID != p.ID {
		t.Fatal("evidence order unstable", err)
	}
}

func TestTypeCommentNotASignatureChange(t *testing.T) {
	p := review(t, changes{"api.go": {"package p\ntype Public struct{\n// old\nX int\n}", "package p\ntype Public struct{\n// new\nX int\n}"}}, "")
	if len(p.Report.Watch) > 0 || len(p.Report.FoldedFormatting) != 0 {
		t.Fatal(p.Report)
	}
}

func TestOnlyImportConsumersAreCoupled(t *testing.T) {
	p := review(t, changes{"f.go": {
		"package p\n\nfunc A(){println(1)}\n\nfunc B(){println(2)}\n\nfunc Other(){println(3)}",
		"package p\nimport \"fmt\"\n\nfunc A(){fmt.Println(1)}\n\nfunc B(){fmt.Println(2)}\n\nfunc Other(){println(4)}",
	}}, "")
	other := bySymbol(t, p, "Other")
	if !other.CanDrop {
		t.Fatal("unrelated edit blocked")
	}
	var related []string
	for _, c := range p.Report.Clusters {
		if c.ID != other.ID {
			related = append(related, c.ID)
		}
	}
	a, err := BuildActionPlan(p, model.Drop, related, &p.Snapshot)
	if err != nil || !strings.Contains(string(a.Files[0].TargetBytes), "println(4)") || strings.Contains(string(a.Files[0].TargetBytes), "fmt") {
		t.Fatal(err)
	}
}

func TestConnectedImportConsumers(t *testing.T) {
	const before = "package p\n\nfunc A(){println(1)}\n\nfunc B(){println(2)}\n\nfunc Other(){println(3)}"
	const after = "package p\nimport \"fmt\"\n\nfunc A(){fmt.Println(1); B()}\n\nfunc B(){fmt.Println(2)}\n\nfunc Other(){println(4)}"
	p := review(t, changes{"f.go": {before, after}}, "")
	c, other := bySymbol(t, p, "A"), bySymbol(t, p, "Other")
	if len(p.Report.Clusters) != 2 || c.ID != bySymbol(t, p, "B").ID || c.ID == other.ID || c.Kind != "Connected" || len(c.Atoms) != 3 || !c.CanStage || !c.CanDrop || !other.CanDrop || len(p.Report.SharedImports) != 0 {
		t.Fatalf("groups=%d atoms=%d shared=%v stage=%v drop=%v", len(p.Report.Clusters), len(c.Atoms), p.Report.SharedImports, c.CanStage, c.CanDrop)
	}
	if len(c.Evidence) != 1 || c.Evidence[0].Symbols[2].Name != "B" {
		t.Fatal(c.Evidence)
	}
	for _, sym := range c.Symbols {
		if sym.Kind == "import" {
			t.Fatal(sym)
		}
	}
	for _, tc := range []struct {
		op       model.ActionOp
		id, want string
	}{
		{model.Stage, c.ID, strings.Replace(after, "println(4)", "println(3)", 1)},
		{model.Drop, c.ID, strings.Replace(before, "println(3)", "println(4)", 1)},
		{model.Drop, other.ID, strings.Replace(after, "println(4)", "println(3)", 1)},
	} {
		a, err := BuildActionPlan(p, tc.op, []string{tc.id}, &p.Snapshot)
		if err != nil || len(a.Files) != 1 || string(a.Files[0].TargetBytes) != tc.want {
			t.Fatal(tc, err)
		}
	}
}

func TestImportDoesNotCreateEvidence(t *testing.T) {
	p := review(t, changes{"a.go": {
		"package p\n\nfunc A(){println(1)}\nfunc B(){println(2)}",
		"package p\nimport \"fmt\"\n\nfunc A(){fmt.Println(1)}\nfunc B(){fmt.Println(2)}",
	}}, "")
	c := bySymbol(t, p, "A")
	if len(p.Report.Clusters) != 1 || c.Kind != "Standalone" || len(c.Evidence) != 0 || !c.CanDrop {
		t.Fatal(c)
	}
}

func TestUntrackedRestrictionOnce(t *testing.T) {
	p := review(t, changes{"a.go": {"", "package p\nfunc A(){B()}"}, "b.go": {"", "package p\nfunc B(){}"}}, "")
	for i := range p.Snapshot.Files {
		f := &p.Snapshot.Files[i]
		if !f.Head.Exists {
			f.Status = model.Untracked
			f.Untracked = true
			f.Unstaged = false
		}
	}
	q, err := Analyze(&p.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	c := bySymbol(t, q, "A")
	if len(c.Atoms) != 2 || !c.CanStage || c.CanDrop || len(c.Restrictions) != 1 || !strings.Contains(c.Restrictions[0], "drop disabled") {
		t.Fatal(c)
	}
}

func TestClusterDisplaySymbols(t *testing.T) {
	p := review(t, changes{
		"new.go":  {"", "package p\nimport \"fmt\"\ntype Value int\nfunc Show(v Value){fmt.Println(v)}"},
		"only.go": {"package p\n", "package p\nimport _ \"strings\"\n"},
	}, "")
	c := bySymbol(t, p, "Show")
	if len(c.Symbols) != 2 || bySymbol(t, p, "Value").ID != c.ID {
		t.Errorf("mixed symbols: %v", c.Symbols)
	}
	only := bySymbol(t, p, "strings")
	if only.Kind != "Standalone" || len(only.Symbols) != 1 || only.Symbols[0].Kind != "import" {
		t.Fatal(only)
	}
}

func TestExportedTypeSummary(t *testing.T) {
	p := review(t, changes{"x.go": {
		"package p\ntype Facts struct {\n ID int\n}\ntype API interface {\n Old()\n}\ntype Alias int",
		"package p\ntype Facts struct {\n ID int\n // new\n Active bool\n}\ntype API interface {\n One()\n Two()\n Three()\n Four()\n}\ntype Alias string",
	}}, "")
	if len(p.Report.Watch) != 3 {
		t.Fatal(p.Report.Watch)
	}
	facts, api, alias := p.Report.Watch[0], p.Report.Watch[1], p.Report.Watch[2]
	for _, w := range p.Report.Watch {
		if strings.ContainsAny(w.Before+w.After, "\r\n\t") || len(w.Before)+len(w.After) > 120 {
			t.Errorf("unbounded summary: %q -> %q", w.Before, w.After)
		}
	}
	if !strings.HasPrefix(facts.Before, "Facts struct") || !strings.Contains(facts.After, "Active bool") || strings.Contains(facts.After, "ID int") || strings.Contains(facts.After, "//") {
		t.Error(facts)
	}
	if !strings.Contains(api.Before, "Old()") || !strings.Contains(api.After, "Three()") || !strings.Contains(api.After, "+1 more") || strings.Contains(api.After, "Four()") {
		t.Error(api)
	}
	if alias.Before != "Alias int" || alias.After != "Alias string" {
		t.Error(alias)
	}
}

func TestRemovedLocalCalls(t *testing.T) {
	p := review(t, changes{"x.go": {
		"package p\nimport \"fmt\"\nfunc local(){}\nfunc Keep(){_ = fmt.Sprintf(\"%d\",1); local()}\nfunc gone(){local()}",
		"package p\nfunc local(){}\nfunc Keep(){}",
	}}, "")
	var calls []string
	for _, w := range p.Report.Watch {
		if w.Reason == "removed direct call" {
			calls = append(calls, w.Before)
		}
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "Keep -> ") || !strings.HasSuffix(calls[0], ".local") {
		t.Fatal(calls)
	}
}
