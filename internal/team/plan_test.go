package team

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePlan(t *testing.T) {
	rawJSON := `{"version":1,"summary":"Test","parallel":{"workers":2,"reason":"2 parts"},"tasks":[{"id":"a","title":"A","description":"Do A","owns":["a/**"],"size":"small"}]}`

	p, err := ParsePlan([]byte(rawJSON))
	if err != nil {
		t.Fatalf("ParsePlan(raw) error: %v", err)
	}
	if p.Summary != "Test" || len(p.Tasks) != 1 || p.Tasks[0].ID != "a" {
		t.Fatalf("unexpected parsed plan: %+v", p)
	}

	fenced := "Here is the plan:\n\n```json\n" + rawJSON + "\n```\n\nLet me know!"
	p2, err := ParsePlan([]byte(fenced))
	if err != nil {
		t.Fatalf("ParsePlan(fenced) error: %v", err)
	}
	if p2.Summary != "Test" || len(p2.Tasks) != 1 {
		t.Fatalf("unexpected parsed fenced plan: %+v", p2)
	}

	if _, err := ParsePlan([]byte("   ")); err == nil {
		t.Fatal("expected error for empty input")
	}
	if _, err := ParsePlan([]byte("{not valid json")); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func validSamplePlan() *Plan {
	return &Plan{
		Version: 1,
		Summary: "Quota CLI",
		Parallel: ParallelSpec{
			Workers: 2,
			Reason:  "2 independent providers; CLI depends on them",
		},
		Check: "go test ./...",
		Contract: &ContractSpec{
			Description: "Shared types and stubs",
			Owns:        []string{"go.mod", "internal/report/**"},
			Scaffolds:   []string{"internal/provider/*/stub.go"},
			Check:       "go build ./...",
		},
		Tasks: []TaskSpec{
			{
				ID:           "claude",
				Title:        "Claude provider",
				Description:  "Implement claude provider",
				Owns:         []string{"internal/provider/claude/**"},
				SpecSections: []string{"S1.1"},
				Size:         "small",
				Model:        "codex:luna",
			},
			{
				ID:          "codex",
				Title:       "Codex provider",
				Description: "Implement codex provider",
				Owns:        []string{"internal/provider/codex/**"},
				Size:        "small",
				Model:       "pi:hydrogen",
			},
			{
				ID:          "cli",
				Title:       "CLI",
				Description: "Wire CLI",
				Owns:        []string{"cmd/tokleft/**"},
				DependsOn:   []string{"claude", "codex"},
				Size:        "large",
				Model:       "codex:astra",
			},
		},
	}
}

func TestValidatePlanSuccessAndWaves(t *testing.T) {
	p := validSamplePlan()
	opts := ValidatePlanOpts{
		TOC: []TOCSection{
			{ID: "S1", Level: 1, Title: "Providers", Path: "Providers"},
			{ID: "S1.1", Level: 2, Title: "Claude", Path: "Providers > Claude"},
		},
		RepoFiles:   []string{"internal/provider/claude/stub.go", "internal/provider/codex/stub.go"},
		ParallelMax: 6,
		ResolveModel: func(spec string) error {
			return nil
		},
	}

	errs := ValidatePlan(p, opts)
	if len(errs) != 0 {
		t.Fatalf("expected no validation errors, got: %v", errs)
	}

	if p.Tasks[0].Wave != 1 || p.Tasks[1].Wave != 1 || p.Tasks[2].Wave != 2 {
		t.Fatalf("unexpected waves: claude=%d codex=%d cli=%d", p.Tasks[0].Wave, p.Tasks[1].Wave, p.Tasks[2].Wave)
	}
}

func TestValidatePlanErrors(t *testing.T) {
	t.Run("task ID length and pattern", func(t *testing.T) {
		p := validSamplePlan()
		p.Tasks[0].ID = "this-task-id-is-way-too-long"
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}})
		if len(errs) == 0 {
			t.Fatal("expected error for >20 char task ID")
		}
	})

	t.Run("overlapping task owns", func(t *testing.T) {
		p := validSamplePlan()
		p.Tasks[1].Owns = []string{"internal/provider/**"}
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}})
		if len(errs) == 0 {
			t.Fatal("expected error for overlapping task owns")
		}
	})

	t.Run("contract owns overlaps task owns", func(t *testing.T) {
		p := validSamplePlan()
		p.Tasks[0].Owns = append(p.Tasks[0].Owns, "internal/report/types.go")
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}})
		if len(errs) == 0 {
			t.Fatal("expected error for contract.owns vs task.owns overlap")
		}
	})

	t.Run("contract owns overlaps scaffolds", func(t *testing.T) {
		p := validSamplePlan()
		p.Contract.Scaffolds = append(p.Contract.Scaffolds, "internal/report/stub.go")
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}})
		if len(errs) == 0 {
			t.Fatal("expected error for contract.owns vs contract.scaffolds overlap")
		}
	})

	t.Run("uncovered scaffold", func(t *testing.T) {
		p := validSamplePlan()
		p.Contract.Scaffolds = []string{"internal/provider/agy/stub.go"}
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}})
		if len(errs) == 0 {
			t.Fatal("expected error for uncovered scaffold")
		}
	})

	t.Run("dependency cycle", func(t *testing.T) {
		p := validSamplePlan()
		p.Tasks[0].DependsOn = []string{"cli"}
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}})
		if len(errs) == 0 {
			t.Fatal("expected error for dependency cycle")
		}
	})

	t.Run("missing spec section", func(t *testing.T) {
		p := validSamplePlan()
		p.Tasks[0].SpecSections = []string{"S99.9"}
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}})
		if len(errs) == 0 {
			t.Fatal("expected error for missing spec section")
		}
	})

	t.Run("unresolvable model", func(t *testing.T) {
		p := validSamplePlan()
		errs := ValidatePlan(p, ValidatePlanOpts{
			TOC: []TOCSection{{ID: "S1.1"}},
			ResolveModel: func(spec string) error {
				if spec == "codex:astra" {
					return errors.New("unknown model")
				}
				return nil
			},
		})
		if len(errs) == 0 {
			t.Fatal("expected error for unresolvable model")
		}
	})

	t.Run("parallel bounds and reason", func(t *testing.T) {
		p := validSamplePlan()
		p.Parallel = ParallelSpec{Workers: 0, Reason: ""}
		errs := ValidatePlan(p, ValidatePlanOpts{TOC: []TOCSection{{ID: "S1.1"}}, ParallelMax: 4})
		if len(errs) < 2 {
			t.Fatalf("expected parallel workers and reason errors, got %v", errs)
		}
	})
}

func TestDetectDefaultCheckAndRepoOverview(t *testing.T) {
	goDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module example.com/test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DetectDefaultCheck(goDir); got != "go build ./... && go vet ./... && go test ./..." {
		t.Fatalf("DetectDefaultCheck(go) = %q", got)
	}
	overview := BuildRepoOverview(goDir)
	if !strings.Contains(overview, "go build ./...") || !strings.Contains(overview, "main.go") {
		t.Fatalf("unexpected overview:\n%s", overview)
	}

	rustDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(rustDir, "Cargo.toml"), []byte("[package]\n"), 0o644)
	if got := DetectDefaultCheck(rustDir); got != "cargo test" {
		t.Fatalf("DetectDefaultCheck(rust) = %q", got)
	}

	nodeDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(nodeDir, "package.json"), []byte("{}"), 0o644)
	if got := DetectDefaultCheck(nodeDir); got != "npm test" {
		t.Fatalf("DetectDefaultCheck(node) = %q", got)
	}

	pyDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(pyDir, "pyproject.toml"), []byte("[project]\n"), 0o644)
	if got := DetectDefaultCheck(pyDir); got != "pytest" {
		t.Fatalf("DetectDefaultCheck(python) = %q", got)
	}
}

func TestBuildPlanningAndContractPrompts(t *testing.T) {
	spec := &Spec{
		Source:  "DESIGN.md",
		Content: "# 1 Overview\nBuild a thing.",
		TOC:     []TOCSection{{ID: "S1", Level: 1, Title: "1 Overview", Path: "1 Overview", StartLine: 1, EndLine: 2}},
	}
	prompt := BuildPlanningPrompt(spec, "Detected default check: `go test ./...`", 6)
	if !strings.Contains(prompt, StagingPlanFile) || !strings.Contains(prompt, "S1: 1 Overview") || !strings.Contains(prompt, "1 <= workers <= 6") {
		t.Fatalf("unexpected planning prompt:\n%s", prompt)
	}

	cp := BuildContractPrompt(validSamplePlan())
	if !strings.Contains(cp, "internal/report/**") || !strings.Contains(cp, "internal/provider/*/stub.go") || !strings.Contains(cp, "go build ./...") {
		t.Fatalf("unexpected contract prompt:\n%s", cp)
	}
}

func TestBuildRepoOverviewIgnoresGitDirEnv(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
			"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "hello.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "hello.go")
	runGit("commit", "-q", "-m", "unique-commit-marker")

	bogus := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(bogus, ".git"))
	t.Setenv("GIT_WORK_TREE", bogus)

	overview := BuildRepoOverview(repo)
	if !strings.Contains(overview, "unique-commit-marker") || !strings.Contains(overview, "hello.go") {
		t.Fatalf("BuildRepoOverview was affected by GIT_DIR/GIT_WORK_TREE:\n%s", overview)
	}
}
