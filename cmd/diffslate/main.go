// Command diffslate reviews and selectively projects byte-preserving edits.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/0xauditx/diffslate/internal/gitx"
	"github.com/0xauditx/diffslate/internal/model"
	"github.com/0xauditx/diffslate/internal/plan"
	"github.com/0xauditx/diffslate/internal/render"
	"github.com/0xauditx/diffslate/internal/tx"
	"github.com/0xauditx/diffslate/internal/watch"
)

const usage = `diffslate [--focus target] [--json] [--expand-noise] [--no-save] [A..B | A...B]
diffslate stage|drop [--dry-run] [--plan plan-id] short-id...
diffslate undo [--force]
diffslate recover
diffslate check [--fail-on-removed-tests] [--fail-on-watchlist] [--worktree] [--json]
diffslate version`

func main() {
	code, err := run(".", os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "diffslate:", err)
		code = 2
	}
	os.Exit(code)
}

// Allow options after operands, in particular "drop ID --dry-run".
func parse(fs *flag.FlagSet, args []string) error {
	var flags, operands []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			operands = append(operands, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") {
			operands = append(operands, arg)
			continue
		}
		flags = append(flags, arg)
		if arg == "--plan" || arg == "--focus" || arg == "-plan" || arg == "-focus" {
			i++
			if i == len(args) || strings.HasPrefix(args[i], "-") || args[i] == "" {
				return fmt.Errorf("%s requires a value", arg)
			}
			flags = append(flags, args[i])
		}
	}
	return fs.Parse(append(append(flags, "--"), operands...))
}

func run(dir string, args []string, out io.Writer) (int, error) {
	cmd := "review"
	if len(args) > 0 {
		switch args[0] {
		case "version", "stage", "drop", "check", "undo", "recover":
			cmd, args = args[0], args[1:]
		case "--help", "-h", "help":
			_, err := fmt.Fprintln(out, usage)
			return 0, err
		}
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var opts render.Options
	var focus, pid string
	var dry, force, noSave, worktree, failTests, failWatch bool
	switch cmd {
	case "review":
		fs.StringVar(&focus, "focus", "", "symbol or path")
		fs.BoolVar(&noSave, "no-save", false, "do not save plan")
		fs.BoolVar(&opts.ExpandNoise, "expand-noise", false, "show formatting edits")
	case "stage", "drop":
		fs.StringVar(&pid, "plan", "", "plan ID")
		fs.BoolVar(&dry, "dry-run", false, "validate without applying")
	case "undo":
		fs.BoolVar(&force, "force", false, "allow drift")
	case "check":
		fs.BoolVar(&worktree, "worktree", false, "review combined worktree")
		fs.BoolVar(&failTests, "fail-on-removed-tests", false, "fail on deleted tests")
		fs.BoolVar(&failWatch, "fail-on-watchlist", false, "fail on any watch item")
	}
	if cmd == "review" || cmd == "check" {
		fs.BoolVar(&opts.JSON, "json", false, "JSON output")
	}
	if err := parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintln(out, usage)
			return 0, err
		}
		return 2, err
	}
	switch cmd {
	case "review":
		if fs.NArg() > 1 || fs.NArg() == 1 && !strings.Contains(fs.Arg(0), "..") {
			return 2, errors.New(usage)
		}
	case "stage", "drop":
		if fs.NArg() == 0 {
			return 2, errors.New("provide at least one action ID")
		}
	default:
		if fs.NArg() != 0 {
			return 2, errors.New(usage)
		}
	}
	if cmd == "version" {
		_, err := fmt.Fprintln(out, "diffslate v0.1-alpha")
		return 0, err
	}
	repo, err := gitx.Open(dir)
	if err != nil {
		return 2, err
	}
	switch cmd {
	case "stage", "drop":
		return 0, apply(repo, model.ActionOp(cmd), pid, fs.Args(), dry, out)
	case "undo":
		return 0, tx.Undo(repo, force)
	case "recover":
		return 0, tx.Recover(repo)
	}
	var s *model.Snapshot
	if fs.NArg() == 1 {
		s, err = repo.RevRangeSnapshot(fs.Arg(0), "")
	} else {
		s, err = repo.Snapshot()
	}
	if err != nil {
		return 2, err
	}
	if cmd == "check" {
		if !worktree {
			s = gitx.IndexView(s)
		}
		s.ReadOnly = true
	}
	p, err := plan.AnalyzeFocus(s, focus)
	if err != nil {
		return 2, err
	}
	opts.Saved = cmd == "review" && !noSave
	if opts.Saved {
		if err = plan.Save(repo, p); err != nil {
			return 2, err
		}
	}
	if err = render.Write(out, p, opts); err != nil {
		return 2, err
	}
	for _, item := range p.Report.Watch {
		if failWatch || failTests && item.Reason == watch.RemovedTest {
			return 1, nil
		}
	}
	return 0, nil
}

func apply(repo *gitx.Repo, op model.ActionOp, pid string, ids []string, dry bool, out io.Writer) error {
	var p *model.PlanSnapshot
	for _, id := range ids {
		other, _, err := plan.Resolve(repo, pid, id)
		if err != nil {
			return err
		}
		if p != nil && p.ID != other.ID {
			return errors.New("selection spans different plans")
		}
		p = other
	}
	if p.ReadOnly {
		return errors.New("rev-range plan is read-only")
	}
	live, err := repo.Snapshot()
	if err != nil {
		return err
	}
	action, err := plan.BuildActionPlan(p, op, ids, live)
	if err != nil {
		return err
	}
	action.DryRun = dry
	if err = tx.Apply(repo, action); err != nil {
		return err
	}
	label := "applied"
	if dry {
		label = "dry-run"
	}
	for _, f := range action.Files {
		if _, err = fmt.Fprintf(out, "%s %s %q  %s -> %s\n", label, op, f.Path, f.ExpectedBeforeHash, f.ExpectedAfterHash); err != nil {
			return err
		}
	}
	return nil
}
