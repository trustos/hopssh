package cigate

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A job that GitHub skips skips every job that needs it, directly or through
// others, unless that job's if: has a status function (!cancelled(), always(),
// failure() or cancelled()). Without one, GitHub adds success() to the condition,
// and success() is false when any job the job needs was skipped. On 2026-12-15
// release.yml's release job had no if: and needed sign, which ran, but sign needs
// build, which mode promote skips: the release was skipped though sign and the gate
// passed, and no Go file was uploaded (v0.11.39). The checks here read every
// workflow for that shape, and model which jobs run in each mode of the promotion.

// statusFuncs are the functions that stop GitHub from adding success() to a
// job's condition.
var statusFuncs = []string{"!cancelled()", "always()", "failure()", "cancelled()"}

// hasStatusFunc reports whether a job's if: names one of statusFuncs.
func hasStatusFunc(cond string) bool {
	c := norm(cond)
	for _, f := range statusFuncs {
		if strings.Contains(c, f) {
			return true
		}
	}
	return false
}

// unguardedAfterSkip returns the jobs of w that a skipped job skips: one that
// needs (directly or through others) a job with an if:, and whose own if: has no
// status function. The result is sorted.
func unguardedAfterSkip(w graphWorkflow) []string {
	var out []string
	for name := range w.Jobs {
		if hasStatusFunc(w.Jobs[name].If) {
			continue
		}
		for _, d := range transitiveNeeds(w, name) {
			if w.Jobs[d].If != "" {
				out = append(out, name)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// intendedSkips are the jobs a skipped job skips on purpose, keyed "file job",
// with the reason. Keep it minimal: the test fails for an entry that no longer
// applies.
var intendedSkips = map[string]string{
	"release.yml build":  "mode promote builds nothing: the binaries are promoted from build-main.yml, and frontend is skipped with it",
	"release.yml docker": "mode promote retags the image build-main.yml pushed (docker-retag) instead of building it",
}

// TestJobsAfterASkippedJobSayWhetherTheyRun: over every workflow, a job that a
// skipped job skips has a status function in its if:, or is in intendedSkips.
func TestJobsAfterASkippedJobSayWhetherTheyRun(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot(t), ".github", "workflows", "*.yml"))
	if err != nil || len(files) < 5 {
		t.Fatalf("found %d workflows (%v): the scan would not see them all", len(files), err)
	}
	flagged := map[string]bool{}
	for _, path := range files {
		file := filepath.Base(path)
		w, _ := readGraph(t, file)
		for _, name := range unguardedAfterSkip(w) {
			key := file + " " + name
			if intendedSkips[key] != "" {
				flagged[key] = true
				continue
			}
			t.Errorf("%s job %s needs a job that has an if:, and its own if: %q has no !cancelled(), always(), failure() or cancelled(): GitHub skips it when that job is skipped. Add the status function and test the needs' results, or list it in intendedSkips with the reason", file, name, w.Jobs[name].If)
		}
	}
	for key := range intendedSkips {
		if !flagged[key] {
			t.Errorf("intendedSkips lists %s, which no skipped job skips any more: remove the entry", key)
		}
	}
}

// TestSkippedNeedSkipsAJobWithNoCondition: the shape of release.yml's release job
// on v0.11.39, and the fixed one, in a small workflow.
func TestSkippedNeedSkipsAJobWithNoCondition(t *testing.T) {
	var w graphWorkflow
	err := yaml.Unmarshal([]byte(`
jobs:
  locate: {}
  gate: {}
  build:
    needs: locate
    if: ${{ needs.locate.outputs.mode != 'promote' }}
  sign:
    needs: [locate, build, gate]
    if: ${{ !cancelled() && needs.gate.result == 'success' && (needs.build.result == 'success' || needs.locate.outputs.mode == 'promote') }}
  release:
    needs: [sign, gate]
  fixed-release:
    needs: [sign, gate]
    if: ${{ !cancelled() && needs.sign.result == 'success' && needs.gate.result == 'success' }}
`), &w)
	if err != nil {
		t.Fatal(err)
	}
	if got := unguardedAfterSkip(w); !slices.Equal(got, []string{"release"}) {
		t.Errorf("unguarded jobs are %v, want [release]: release needs sign, which needs build, which a promotion skips", got)
	}
}

// condAtom matches the atoms of the release workflows' conditions, as norm
// leaves them: the mode a locate job reports, a need's result, the status
// functions and startsWith on the ref.
var condAtom = regexp.MustCompile(`needs\.([\w-]+)\.outputs\.mode(==|!=)'(\w+)'|needs\.([\w-]+)\.result=='success'|startsWith\(github\.ref,'refs/tags/v'\)|!cancelled\(\)|always\(\)|cancelled\(\)|failure\(\)|success\(\)`)

// condValue evaluates one job's condition. The job gets success() as GitHub gives
// it: allRan is true when every job it needs, through others, ran. An atom the
// model does not know fails the test rather than being guessed.
func condValue(t *testing.T, job, cond, mode string, allRan bool, ran func(string) bool) bool {
	t.Helper()
	c := strings.TrimSuffix(strings.TrimPrefix(norm(cond), "${{"), "}}")
	switch {
	case c == "":
		c = "success()"
	case !hasStatusFunc(cond):
		c = "success()&&(" + c + ")"
	}
	c = condAtom.ReplaceAllStringFunc(c, func(a string) string {
		m := condAtom.FindStringSubmatch(a)
		switch {
		case m[1] != "":
			return boolText((mode == m[3]) == (m[2] == "=="))
		case m[4] != "":
			return boolText(ran(m[4]))
		case a == "success()":
			return boolText(allRan)
		case a == "failure()" || a == "cancelled()":
			return "false" // the model has no failed job
		default: // !cancelled(), always(), startsWith on a tag
			return "true"
		}
	})
	p := &condParser{s: c}
	v := p.or(t, job)
	if p.s != "" {
		t.Fatalf("job %s: condition %q is not modelled (left %q)", job, cond, p.s)
	}
	return v
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// condParser evaluates the boolean expression that condValue leaves: true and
// false, !, &&, || and parentheses, with ! first, then &&, then ||.
type condParser struct{ s string }

func (p *condParser) take(tok string) bool {
	if strings.HasPrefix(p.s, tok) {
		p.s = p.s[len(tok):]
		return true
	}
	return false
}

func (p *condParser) or(t *testing.T, job string) bool {
	v := p.and(t, job)
	for p.take("||") {
		v = p.and(t, job) || v
	}
	return v
}

func (p *condParser) and(t *testing.T, job string) bool {
	v := p.unary(t, job)
	for p.take("&&") {
		v = p.unary(t, job) && v
	}
	return v
}

func (p *condParser) unary(t *testing.T, job string) bool {
	switch {
	case p.take("!"):
		return !p.unary(t, job)
	case p.take("("):
		v := p.or(t, job)
		if !p.take(")") {
			t.Fatalf("job %s: unclosed ( in its condition (left %q)", job, p.s)
		}
		return v
	case p.take("true"):
		return true
	case p.take("false"):
		return false
	}
	t.Fatalf("job %s: condition is not modelled at %q", job, p.s)
	return false
}

// jobsRunIn models one run of w for a tag: mode is what locate reports (promote
// or full), and every job that runs succeeds. A job runs when its condition
// holds, as GitHub reads it: without a status function, success() is added, and
// success() is true only when every job it needs, through others, ran. A skipped
// job is not a failure, so a condition that tests a need's result is true only
// when that need ran. Cycles fail the test.
//
// Not modelled: a job that fails or is cancelled (failure() and cancelled() are
// false, so a failed need is never seen), a run on a branch (startsWith on
// refs/tags/v is true, so release-desktop.yml's branch path is not evaluated),
// and events and matrices. The model reads release.yml and release-desktop.yml
// only. TestJobsAfterASkippedJobSayWhetherTheyRun reads every workflow, but checks
// the shape of each if: and evaluates none.
func jobsRunIn(t *testing.T, w graphWorkflow, mode string) map[string]bool {
	t.Helper()
	const (
		running = iota + 1 // state 0 is a job not visited yet
		done
	)
	state := map[string]int{}
	ran := map[string]bool{}
	var runs func(string) bool
	runs = func(name string) bool {
		j, ok := w.Jobs[name]
		if !ok {
			t.Fatalf("no job %s", name)
		}
		switch state[name] {
		case done:
			return ran[name]
		case running:
			t.Fatalf("job %s needs itself", name)
		}
		state[name] = running
		allRan := true
		for _, d := range transitiveNeeds(w, name) {
			if !runs(d) {
				allRan = false
			}
		}
		ran[name] = condValue(t, name, j.If, mode, allRan, runs)
		state[name] = done
		return ran[name]
	}
	for name := range w.Jobs {
		runs(name)
	}
	return ran
}

// notRun returns the jobs that did not run, sorted.
func notRun(ran map[string]bool) []string {
	var out []string
	for name, r := range ran {
		if !r {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}
