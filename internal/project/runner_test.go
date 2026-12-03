package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	repospkg "tronador-cli/internal/repos"
	toolspkg "tronador-cli/internal/tools"
)

func TestDetectsEveryRegisteredMarker(t *testing.T) {
	registry := DefaultRegistry()
	for _, profile := range registry.Profiles {
		profile := profile
		t.Run(profile.ID, func(t *testing.T) {
			workdir := t.TempDir()
			markerDir := filepath.Join(workdir, ".cloudopsworks")
			if err := os.MkdirAll(markerDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(markerDir, profile.Markers[0].Name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			detection, err := registry.Detect(workdir)
			if err != nil {
				t.Fatal(err)
			}
			if detection.ProfileID != profile.ID || detection.Marker != filepath.ToSlash(filepath.Join(".cloudopsworks", profile.Markers[0].Name)) {
				t.Fatalf("detection = %+v, want %s/%s", detection, profile.ID, profile.Markers[0].Name)
			}
		})
	}
}

func TestDetectRejectsUnknownAmbiguousDirectoryAndSymlinkMarkers(t *testing.T) {
	registry := DefaultRegistry()
	unknown, err := registry.Detect(t.TempDir())
	if err == nil || codeOf(err) != "project_implementation_unknown" || unknown.ProfileID != "" {
		t.Fatalf("unknown detection = %+v, err=%v", unknown, err)
	}

	ambiguous := t.TempDir()
	markerDir := filepath.Join(ambiguous, ".cloudopsworks")
	if err := os.MkdirAll(markerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{".golang", ".python"} {
		if err := os.WriteFile(filepath.Join(markerDir, marker), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registry.Detect(ambiguous); err == nil || codeOf(err) != "project_implementation_ambiguous" {
		t.Fatalf("ambiguous error = %v", err)
	}

	invalidDir := t.TempDir()
	invalidMarkerDir := filepath.Join(invalidDir, ".cloudopsworks")
	if err := os.MkdirAll(filepath.Join(invalidMarkerDir, ".golang"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Detect(invalidDir); err == nil || codeOf(err) != "project_marker_invalid" {
		t.Fatalf("directory marker error = %v", err)
	}

	if runtime.GOOS != "windows" {
		symlinkDir := t.TempDir()
		symlinkMarkerDir := filepath.Join(symlinkDir, ".cloudopsworks")
		if err := os.MkdirAll(symlinkMarkerDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(symlinkDir, "target")
		if err := os.WriteFile(target, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(symlinkMarkerDir, ".golang")); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.Detect(symlinkDir); err == nil || codeOf(err) != "project_marker_invalid" {
			t.Fatalf("symlink marker error = %v", err)
		}
	}
}

func TestDescribeMatchesCapabilityMatrix(t *testing.T) {
	registry := DefaultRegistry()
	wants := map[string][]string{
		"androidsdk": {"init", "version"}, "docker": {"init", "version"}, "dotnet": {"init", "version"},
		"flutter": {"init", "version"}, "go": {"init", "version"}, "java": {"init", "version"},
		"node": {"init", "version"}, "python": {"init", "version"}, "rust": {"init", "version"}, "xcode": {"init", "version"},
		"terraform-module": {"format", "init", "lint"}, "terragrunt": {"clean", "clean-inputs", "format", "init", "lint"},
	}
	for id, want := range wants {
		profile, ok := registry.Profile(id)
		if !ok {
			t.Fatalf("profile %s missing", id)
		}
		got := profile.CapabilityIDs()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s capabilities = %v, want %v", id, got, want)
		}
	}
}

func TestDescribeIncludesFlagAndArgumentSchemas(t *testing.T) {
	workdir := fixture(t, ".terraform-module")
	runner := mustRunner(t, Options{WorkDir: workdir})
	detection, err := runner.Detect()
	if err != nil {
		t.Fatal(err)
	}
	descriptions, err := runner.Describe(detection)
	if err != nil {
		t.Fatal(err)
	}
	for _, description := range descriptions {
		if description.ID != "init" {
			continue
		}
		if len(description.Arguments) != 1 || description.Arguments[0].Name != "provider" || !description.Arguments[0].Required {
			t.Fatalf("init arguments = %+v", description.Arguments)
		}
		if flagNamed(description.Flags, "engine") || !flagNamed(description.Flags, "allow-network") || !flagNamed(description.Flags, "dry-run") {
			t.Fatalf("init flags = %+v", description.Flags)
		}
		return
	}
	t.Fatal("terraform init description missing")
}

func TestPlanRejectsNamespaceAndProviderInjection(t *testing.T) {
	workdir := fixture(t, ".terraform-module")
	runner := mustRunner(t, Options{WorkDir: workdir})
	if _, _, err := runner.Plan("terraform-module", []string{"init"}); err == nil || codeOf(err) != "project_capability_unsupported" {
		t.Fatalf("namespace error = %v", err)
	} else if !strings.Contains(err.Error(), "do not include an implementation namespace") {
		t.Fatalf("namespace error lacks migration hint: %v", err)
	}
	if _, _, err := runner.Plan("init", []string{"aws/credentials"}); err == nil || codeOf(err) != "project_argument_invalid" {
		t.Fatalf("provider injection error = %v", err)
	}
	for _, provider := range []string{"aws", "digitalocean"} {
		t.Run(provider, func(t *testing.T) {
			assertTerraformInitPlan(t, runner, provider)
		})
	}
}

func assertTerraformInitPlan(t *testing.T, runner *Runner, provider string) {
	t.Helper()
	detection, plan, err := runner.Plan("init", []string{provider})
	if err != nil {
		t.Fatal(err)
	}
	if detection.ProfileID != "terraform-module" || len(plan.ToolCalls) != 2 || plan.ToolCalls[0].ToolName != "boilerplate" || !contains(plan.ToolCalls[0].Arguments, "provider="+provider) || plan.ToolCalls[1].ToolName != "git" {
		t.Fatalf("plan = %+v", plan)
	}
	if len(plan.Steps) != 3 || plan.Steps[0].Action != "remove-file" || contains(plan.ToolCalls[0].Arguments, "init") {
		t.Fatalf("terraform init steps = %+v", plan.Steps)
	}
}

func TestTerraformInitStagesOnlyRenderedFiles(t *testing.T) {
	workdir := fixture(t, ".terraform-module")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(workdir, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("module-owned.tf", "# initial\n")
	write("locals.tf", "# old generated file\n")
	initializeGitRepository(t, workdir)
	write("module-owned.tf", "# user work\n")
	write("not-generated.tf", "# untracked user work\n")
	runner := mustRunner(t, Options{
		WorkDir: workdir,
		ToolPaths: map[string]string{
			"boilerplate": executable(t, "boilerplate"),
			"git":         executable(t, "git"),
		},
		NoInstallTools: true,
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			switch call.ToolName {
			case "boilerplate":
				if !contains(call.Arguments, "--var") || !contains(call.Arguments, "provider=digitalocean") {
					t.Fatalf("boilerplate call = %v", call.Arguments)
				}
				write(".cloudopsworks/.provider", "digitalocean\n")
				write("locals.tf", "# new generated file\n")
				write("versions.tf", "# new generated file\n")
			case "git":
				runGit(t, workdir, call.Arguments...)
			}
			return ToolExecution{}, nil
		},
	})
	if _, err := runner.Run(context.Background(), "init", []string{"digitalocean"}); err != nil {
		t.Fatal(err)
	}
	if got := gitOutput(t, workdir, "diff", "--cached", "--name-only"); got != ".cloudopsworks/.provider\nlocals.tf\nversions.tf" {
		t.Fatalf("staged files = %q", got)
	}
	if got := gitOutput(t, workdir, "status", "--short", "--", "module-owned.tf", "not-generated.tf"); !strings.Contains(got, "M module-owned.tf") || !strings.Contains(got, "?? not-generated.tf") {
		t.Fatalf("unrelated files status = %q", got)
	}
}

func TestDryRunDoesNotResolveOrExecuteTools(t *testing.T) {
	workdir := fixture(t, ".golang")
	called := false
	runner := mustRunner(t, Options{WorkDir: workdir, DryRun: true, ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
		called = true
		return ToolExecution{}, errors.New("must not execute")
	}})
	result, err := runner.Run(context.Background(), "init", nil)
	if err != nil {
		t.Fatal(err)
	}
	if called || !result.DryRun || len(result.Tools) != 0 {
		t.Fatalf("dry-run result = %+v, called=%v", result, called)
	}
}

func TestVersionPreservesGitVersionFullSemVerAndUsesRepoConfig(t *testing.T) {
	for _, configName := range []string{"gitversion.yaml", "gitversion.yml"} {
		t.Run(configName, func(t *testing.T) {
			workdir := fixture(t, ".golang")
			configPath := filepath.Join(workdir, ".cloudopsworks", configName)
			if err := os.WriteFile(configPath, []byte("mode: Mainline\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			initializeGitRepository(t, workdir)
			runGit(t, workdir, "tag", "v2.4.5")
			if err := os.WriteFile(filepath.Join(workdir, "intermediate-change"), []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit(t, workdir, "add", "intermediate-change")
			runGit(t, workdir, "commit", "-m", "intermediate change")
			gitversion := executable(t, "gitversion")
			called := []ToolCall{}
			runner := mustRunner(t, Options{
				WorkDir: workdir, ToolPaths: map[string]string{"gitversion": gitversion}, NoInstallTools: true,
				ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
					called = append(called, call)
					return ToolExecution{Stdout: `{"SemVer":"1.8.0-beta.1+69","FullSemVer":"1.8.0-beta.1+69"}`}, nil
				},
			})
			result, err := runner.Run(context.Background(), "version", nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.Version != "1.8.0-beta.1-69" || result.TagCreated || string(mustRead(t, filepath.Join(workdir, "VERSION"))) != "1.8.0-beta.1-69\n" {
				t.Fatalf("version result = %+v", result)
			}
			if len(called) != 1 || called[0].ToolName != "gitversion" || !contains(called[0].Arguments, "FullSemVer") || !contains(called[0].Arguments, "-config") || !contains(called[0].Arguments, filepath.Join(".cloudopsworks", configName)) || contains(called[0].Arguments, "tag") || contains(called[0].Arguments, "push") {
				t.Fatalf("typed calls = %+v", called)
			}
		})
	}
}

func TestVersionUsesExactHeadTagAndGitVersionConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		tag  string
		want string
	}{
		{name: "deploy prerelease tag", tag: "v0.2.8-beta.1+deploy-pepe", want: "0.2.8-beta.1"},
		{name: "deploy release tag", tag: "v0.2.8+deploy-pepe", want: "0.2.8"},
		{name: "beta tag", tag: "v0.2.8-beta.4", want: "0.2.8-beta.4"},
		{name: "alpha tag", tag: "v0.2.8-alpha.1", want: "0.2.8-alpha.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := fixture(t, ".golang")
			configPath := filepath.Join(workdir, ".cloudopsworks", "gitversion.yaml")
			if err := os.WriteFile(configPath, []byte("mode: Mainline\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			initializeGitRepository(t, workdir)
			runGit(t, workdir, "tag", tc.tag)

			calls := []ToolCall{}
			runner := mustRunner(t, Options{
				WorkDir: workdir, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
				ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
					calls = append(calls, call)
					return ToolExecution{Stdout: `{"FullSemVer":"0.2.8-beta.1+0"}`}, nil
				},
			})

			result, err := runner.Run(context.Background(), "version", nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.Version != tc.want || string(mustRead(t, filepath.Join(workdir, "VERSION"))) != tc.want+"\n" {
				t.Fatalf("tagged version result = %+v", result)
			}
			if len(calls) != 1 || calls[0].ToolName != "gitversion" || !contains(calls[0].Arguments, "FullSemVer") || !contains(calls[0].Arguments, "-config") || !contains(calls[0].Arguments, filepath.Join(".cloudopsworks", "gitversion.yaml")) {
				t.Fatalf("GitVersion call = %+v", calls)
			}
		})
	}
}

func TestJavaVersionNormalizesQualifierSeparators(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tag      string
		output   string
		wantFile string
		wantPom  string
	}{
		{
			name:     "GitVersion output",
			output:   `{"FullSemVer":"2.4.6-feature.branch_name.7+build_meta.9"}`,
			wantFile: "2.4.6-feature.branch_name.7+build_meta.9",
			wantPom:  "2.4.6-feature-branch-name-7-build-meta-9",
		},
		{
			name:     "exact tag",
			tag:      "v2.4.6-feature.branch_name.7+build_meta.9",
			output:   `{"FullSemVer":"9.9.9"}`,
			wantFile: "2.4.6-feature.branch_name.7+build_meta.9",
			wantPom:  "2.4.6-feature-branch-name-7-build-meta-9",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := fixture(t, ".java")
			pomPath := filepath.Join(workdir, "pom.xml")
			if err := os.WriteFile(pomPath, []byte("<project>\n  <version>0.1.0</version>\n</project>\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			initializeGitRepository(t, workdir)
			if tc.tag != "" {
				runGit(t, workdir, "tag", tc.tag)
			}

			runner := mustRunner(t, Options{
				WorkDir: workdir, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
				ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: tc.output}, nil
				},
			})
			result, err := runner.Run(context.Background(), "version", nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.Version != tc.wantFile || string(mustRead(t, filepath.Join(workdir, "VERSION"))) != tc.wantFile+"\n" {
				t.Fatalf("version result = %+v", result)
			}
			if got, want := string(mustRead(t, pomPath)), "<project>\n  <version>"+tc.wantPom+"</version>\n</project>\n"; got != want {
				t.Fatalf("pom.xml = %q, want %q", got, want)
			}
		})
	}
}

func TestSnapshotVersionIsLimitedToUntaggedJavaProjects(t *testing.T) {
	t.Run("untagged Java project", func(t *testing.T) {
		workdir := fixture(t, ".java")
		pomPath := filepath.Join(workdir, "pom.xml")
		before := "<project>\n  <version>0.1.0</version>\n</project>\n"
		if err := os.WriteFile(pomPath, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		initializeGitRepository(t, workdir)

		calls := []ToolCall{}
		runner := mustRunner(t, Options{
			WorkDir: workdir, Snapshot: true, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
			ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
				calls = append(calls, call)
				return ToolExecution{Stdout: "2.4.6\n"}, nil
			},
		})

		result, err := runner.Run(context.Background(), "version", nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.Version != "2.4.6-SNAPSHOT" || string(mustRead(t, filepath.Join(workdir, "VERSION"))) != "2.4.6-SNAPSHOT\n" {
			t.Fatalf("snapshot result = %+v", result)
		}
		if got, want := string(mustRead(t, pomPath)), "<project>\n  <version>2.4.6-SNAPSHOT</version>\n</project>\n"; got != want {
			t.Fatalf("pom.xml = %q, want %q", got, want)
		}
		if len(calls) != 1 || !contains(calls[0].Arguments, "MajorMinorPatch") || contains(calls[0].Arguments, "FullSemVer") {
			t.Fatalf("snapshot GitVersion call = %+v", calls)
		}
	})

	for _, tc := range []struct {
		name       string
		marker     string
		capability string
		tagged     bool
	}{
		{name: "non-Java version", marker: ".golang", capability: "version"},
		{name: "Java non-version capability", marker: ".java", capability: "init"},
		{name: "tagged Java version", marker: ".java", capability: "version", tagged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := fixture(t, tc.marker)
			if tc.tagged {
				initializeGitRepository(t, workdir)
				runGit(t, workdir, "tag", "v2.4.6")
			}
			called := false
			runner := mustRunner(t, Options{
				WorkDir: workdir, Snapshot: true, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
				ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
					called = true
					return ToolExecution{Stdout: "2.4.6\n"}, nil
				},
			})

			if _, err := runner.Run(context.Background(), tc.capability, nil); err == nil || codeOf(err) != "project_snapshot_unsupported" {
				t.Fatalf("snapshot error = %v", err)
			}
			if called {
				t.Fatal("snapshot validation unexpectedly invoked GitVersion")
			}
		})
	}
}

func TestPlainVersionUsesMajorMinorPatchForNodeAndPython(t *testing.T) {
	for _, tc := range []struct {
		profile  string
		marker   string
		metadata string
		contents string
	}{
		{profile: "node", marker: ".node", metadata: "package.json", contents: "{\n  \"version\": \"0.1.0\"\n}\n"},
		{profile: "python", marker: ".python", metadata: "pyproject.toml", contents: "[project]\nversion = \"0.1.0\"\n"},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			workdir := fixture(t, tc.marker)
			if err := os.WriteFile(filepath.Join(workdir, tc.metadata), []byte(tc.contents), 0o644); err != nil {
				t.Fatal(err)
			}
			initializeGitRepository(t, workdir)
			runGit(t, workdir, "tag", "v2.4.6-beta.1")

			calls := []ToolCall{}
			runner := mustRunner(t, Options{
				WorkDir: workdir, Plain: true, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
				ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
					calls = append(calls, call)
					return ToolExecution{Stdout: "2.4.7\n"}, nil
				},
			})

			result, err := runner.Run(context.Background(), "version", nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.Version != "2.4.7" || string(mustRead(t, filepath.Join(workdir, "VERSION"))) != "2.4.7\n" {
				t.Fatalf("plain result = %+v", result)
			}
			if len(calls) != 1 || !contains(calls[0].Arguments, "MajorMinorPatch") || contains(calls[0].Arguments, "FullSemVer") {
				t.Fatalf("plain GitVersion call = %+v", calls)
			}
			if got := string(mustRead(t, filepath.Join(workdir, tc.metadata))); !strings.Contains(got, "2.4.7") {
				t.Fatalf("metadata = %q, want plain version", got)
			}
		})
	}
}

func TestPlainVersionIsLimitedToNodeAndPythonProjects(t *testing.T) {
	for _, tc := range []struct {
		name       string
		marker     string
		capability string
	}{
		{name: "other application version", marker: ".golang", capability: "version"},
		{name: "Node non-version capability", marker: ".node", capability: "init"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := mustRunner(t, Options{WorkDir: fixture(t, tc.marker), Plain: true})
			if _, err := runner.Run(context.Background(), tc.capability, nil); err == nil || codeOf(err) != "project_plain_unsupported" {
				t.Fatalf("plain error = %v", err)
			}
		})
	}
}

func TestPlainCapabilityIsAdvertisedOnlyForNodeAndPythonVersion(t *testing.T) {
	for _, tc := range []struct {
		profile string
		want    bool
	}{
		{profile: "node", want: true},
		{profile: "python", want: true},
		{profile: "java", want: false},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			workdir := fixture(t, markerForProfile(t, tc.profile))
			runner := mustRunner(t, Options{WorkDir: workdir})
			detection, err := runner.Detect()
			if err != nil {
				t.Fatal(err)
			}
			descriptions, err := runner.Describe(detection)
			if err != nil {
				t.Fatal(err)
			}
			for _, description := range descriptions {
				if description.ID == "version" {
					if got := flagNamed(description.Flags, "plain"); got != tc.want {
						t.Fatalf("plain advertised = %v, want %v; flags = %+v", got, tc.want, description.Flags)
					}
					return
				}
			}
			t.Fatal("version capability missing")
		})
	}
}

func TestSnapshotCapabilityIsAdvertisedOnlyForJavaVersion(t *testing.T) {
	for _, tc := range []struct {
		profile string
		want    bool
	}{
		{profile: "java", want: true},
		{profile: "go", want: false},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			workdir := fixture(t, markerForProfile(t, tc.profile))
			runner := mustRunner(t, Options{WorkDir: workdir})
			detection, err := runner.Detect()
			if err != nil {
				t.Fatal(err)
			}
			descriptions, err := runner.Describe(detection)
			if err != nil {
				t.Fatal(err)
			}
			for _, description := range descriptions {
				if description.ID == "version" {
					if got := flagNamed(description.Flags, "snapshot"); got != tc.want {
						t.Fatalf("snapshot advertised = %v, want %v; flags = %+v", got, tc.want, description.Flags)
					}
					return
				}
			}
			t.Fatal("version capability missing")
		})
	}
}

func TestVersionSuppressesGitVersionOutputButPreservesCapture(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell process fixture is POSIX-specific")
	}
	workdir := fixture(t, ".golang")
	gitversion := shellExecutable(t, "gitversion", `printf '{"SemVer":"2.4.6"}\n'
printf 'gitversion warning\n' >&2`)
	var stdout, stderr bytes.Buffer
	runner := mustRunner(t, Options{WorkDir: workdir, ToolPaths: map[string]string{"gitversion": gitversion}, NoInstallTools: true, Stdout: &stdout, Stderr: &stderr})

	result, err := runner.Run(context.Background(), "version", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := stdout.String(), "Generated version 2.4.6 in VERSION (tag_created=false)\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want no GitVersion output", stderr.String())
	}
	if result.Stdout != "{\"SemVer\":\"2.4.6\"}\n" || result.Stderr != "gitversion warning\n" {
		t.Fatalf("captured output = %q/%q", result.Stdout, result.Stderr)
	}
}

func TestVersionFailureReplaysCapturedGitVersionOutput(t *testing.T) {
	workdir := fixture(t, ".golang")
	cases := []struct {
		name      string
		execution ToolExecution
		err       error
	}{
		{name: "process error", execution: ToolExecution{Stdout: "stdout\n", Stderr: "stderr\n"}, err: errors.New("launch failed")},
		{name: "non-zero exit", execution: ToolExecution{Stdout: "stdout\n", Stderr: "stderr\n", ExitStatus: 17}},
		{name: "empty version", execution: ToolExecution{Stderr: "stderr\n"}},
		{name: "invalid semver", execution: ToolExecution{Stdout: `{"SemVer":"not-a-version"}` + "\n", Stderr: "stderr\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var terminal bytes.Buffer
			runner := mustRunner(t, Options{
				WorkDir: workdir, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true, Stdout: &terminal, Stderr: &terminal,
				ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) { return tc.execution, tc.err },
			})
			_, err := runner.Run(context.Background(), "version", nil)
			if err == nil {
				t.Fatal("version unexpectedly succeeded")
			}
			if got, want := terminal.String(), tc.execution.Stderr+tc.execution.Stdout; got != want {
				t.Fatalf("terminal output = %q, want stderr then stdout %q", got, want)
			}
			var projectErr *Error
			if !errors.As(err, &projectErr) || projectErr.Stdout != tc.execution.Stdout || projectErr.Stderr != tc.execution.Stderr {
				t.Fatalf("error did not preserve capture: %+v", err)
			}
		})
	}
}

func TestVersionJSONFailureDoesNotReplayGitVersionOutput(t *testing.T) {
	workdir := fixture(t, ".golang")
	var terminal bytes.Buffer
	runner := mustRunner(t, Options{
		WorkDir: workdir, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true, JSON: true, Stdout: &terminal, Stderr: &terminal,
		ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
			return ToolExecution{Stdout: "stdout\n", Stderr: "stderr\n", ExitStatus: 1}, nil
		},
	})
	if _, err := runner.Run(context.Background(), "version", nil); err == nil {
		t.Fatal("version unexpectedly succeeded")
	}
	if terminal.Len() != 0 {
		t.Fatalf("JSON mode leaked GitVersion output: %q", terminal.String())
	}
}

func TestGitVersionCallsUseSuppressionAndOptionalConfig(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configName string
	}{
		{name: "absent"},
		{name: "yaml", configName: "gitversion.yaml"},
		{name: "yml", configName: "gitversion.yml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := t.TempDir()
			if tc.configName != "" {
				config := filepath.Join(workdir, ".cloudopsworks", tc.configName)
				if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(config, []byte("mode: Mainline\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, binding := range []CapabilityBinding{
				{Operation: "generate-version"},
				{Operation: "application-init"},
			} {
				steps, err := buildOperationSteps(binding, Detection{ProfileID: "docker"}, nil, workdir, false, false, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, step := range steps {
					if step.Call == nil || step.Call.ToolName != "gitversion" {
						continue
					}
					if !step.Call.SuppressOutput {
						t.Fatalf("GitVersion call was not suppressed: %+v", step.Call)
					}
					if tc.configName == "" && contains(step.Call.Arguments, "-config") {
						t.Fatalf("unexpected config flag: %+v", step.Call.Arguments)
					}
					if tc.configName != "" && !contains(step.Call.Arguments, filepath.Join(".cloudopsworks", tc.configName)) {
						t.Fatalf("missing config path in %+v", step.Call.Arguments)
					}
				}
			}
			fullSteps, err := buildOperationSteps(CapabilityBinding{Operation: "application-init"}, Detection{ProfileID: "flutter"}, nil, workdir, false, false, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(fullSteps) < 2 || fullSteps[1].Call == nil || !fullSteps[1].Call.SuppressOutput {
				t.Fatalf("full-version call = %+v", fullSteps)
			}
		})
	}
}

func TestVersionUpdatesProfileMetadata(t *testing.T) {
	cases := []struct {
		profile string
		name    string
		before  string
		after   string
	}{
		{profile: "docker", name: "package.json", before: "{\n  \"version\": \"0.1.0\"\n}\n", after: "{\n  \"version\": \"2.4.6\"\n}\n"},
		{profile: "flutter", name: "pubspec.yaml", before: "name: app\nversion: 0.1.0\n", after: "name: app\nversion: 2.4.6\n"},
		{profile: "java", name: "pom.xml", before: "<project>\n  <parent><version>9.9.9</version></parent>\n  <version>0.1.0</version>\n  <dependencies><dependency><version>8.8.8</version></dependency></dependencies>\n</project>\n", after: "<project>\n  <parent><version>9.9.9</version></parent>\n  <version>2.4.6</version>\n  <dependencies><dependency><version>8.8.8</version></dependency></dependencies>\n</project>\n"},
		{profile: "node", name: "package.json", before: "{\n  \"version\": \"0.1.0\",\n  \"name\": \"app\"\n}\n", after: "{\n  \"version\": \"2.4.6\",\n  \"name\": \"app\"\n}\n"},
		{profile: "python", name: "pyproject.toml", before: "[project]\nversion = \"0.1.0\"\n", after: "[project]\nversion = \"2.4.6\"\n"},
		{profile: "rust", name: "Cargo.toml", before: "[package]\nversion = \"0.1.0\"\n\n[dependencies]\nother = { version = \"8.8.8\" }\n", after: "[package]\nversion = \"2.4.6\"\n\n[dependencies]\nother = { version = \"8.8.8\" }\n"},
	}
	for _, tc := range cases {
		t.Run(tc.profile, func(t *testing.T) {
			workdir := fixture(t, markerForProfile(t, tc.profile))
			if err := os.WriteFile(filepath.Join(workdir, tc.name), []byte(tc.before), 0o644); err != nil {
				t.Fatal(err)
			}
			runner := mustRunner(t, Options{
				WorkDir: workdir, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
				ExecuteTool: func(_ context.Context, _ ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: `{"SemVer":"2.4.6"}`}, nil
				},
			})
			if _, err := runner.Run(context.Background(), "version", nil); err != nil {
				t.Fatal(err)
			}
			if got := string(mustRead(t, filepath.Join(workdir, tc.name))); got != tc.after {
				t.Fatalf("metadata = %q, want %q", got, tc.after)
			}
		})
	}
}

func TestAutoEngineRejectsBothExplicitCandidates(t *testing.T) {
	runner := mustRunner(t, Options{
		WorkDir: fixture(t, ".terraform-module"), NoInstallTools: true,
		Engine: "auto",
		ToolPaths: map[string]string{
			"terraform": executable(t, "terraform"),
			"tofu":      executable(t, "tofu"),
		},
	})
	if _, err := runner.Run(context.Background(), "format", nil); err == nil || codeOf(err) != "project_tool_selection_ambiguous" {
		t.Fatalf("auto engine error = %v", err)
	}
}

func TestToolExitStatusIsPreserved(t *testing.T) {
	runner := mustRunner(t, Options{
		WorkDir: fixture(t, ".terraform-module"), ToolPaths: map[string]string{"terraform": executable(t, "terraform")},
		NoInstallTools: true, Engine: "terraform",
		ExecuteTool: func(_ context.Context, _ ToolCall) (ToolExecution, error) {
			return ToolExecution{ExitStatus: 7, Stderr: "validation failed\n"}, nil
		},
	})
	_, err := runner.Run(context.Background(), "format", nil)
	if err == nil || codeOf(err) != "project_operation_failed" {
		t.Fatalf("operation error = %v", err)
	}
	var projectErr *Error
	if !errors.As(err, &projectErr) || projectErr.ExitStatus != 7 {
		t.Fatalf("operation error status = %+v, want 7", projectErr)
	}
}

func TestExecuteToolPropagatesStdinAndStreamsCapturedOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell process fixture is POSIX-specific")
	}
	var stdout, stderr bytes.Buffer
	workdir := t.TempDir()
	tool := shellExecutable(t, "stdio-tool", `input=$(cat)
printf 'stdout:%s\n' "$input"
printf 'stderr:%s\n' "$input" >&2`)
	runner := mustRunner(t, Options{
		WorkDir: workdir,
		Stdin:   strings.NewReader("payload\n"),
		Stdout:  &stdout,
		Stderr:  &stderr,
	})

	execution, err := runner.executeTool(context.Background(), ToolCall{ResolvedExecutable: tool, WorkingDirectory: workdir})
	if err != nil {
		t.Fatal(err)
	}
	if execution.Stdout != "stdout:payload\n" || execution.Stderr != "stderr:payload\n" || execution.ExitStatus != 0 {
		t.Fatalf("execution = %+v", execution)
	}
	if stdout.String() != execution.Stdout || stderr.String() != execution.Stderr {
		t.Fatalf("streamed output = %q/%q, captured = %q/%q", stdout.String(), stderr.String(), execution.Stdout, execution.Stderr)
	}
}

func TestTerragruntInitStreamsRealToolOutputOnceAndPreservesCaptures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell process fixture is POSIX-specific")
	}
	workdir := fixture(t, ".iac")
	boilerplate := shellExecutable(t, "boilerplate", `input=$(cat)
printf 'boilerplate stdout:%s\n' "$input"
printf 'boilerplate stderr:%s\n' "$input" >&2`)
	terragrunt := shellExecutable(t, "terragrunt", `printf 'terragrunt stdout\n'
printf 'terragrunt stderr\n' >&2`)
	var stdout, stderr bytes.Buffer
	runner := mustRunner(t, Options{
		WorkDir: workdir,
		Stdin:   strings.NewReader("pipeline-input\n"),
		Stdout:  &stdout,
		Stderr:  &stderr,
		ToolPaths: map[string]string{
			"boilerplate": boilerplate,
			"terragrunt":  terragrunt,
		},
		NoInstallTools: true,
	})

	result, err := runner.Run(context.Background(), "init", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStdout := "boilerplate stdout:pipeline-input\nterragrunt stdout\nproject terragrunt init completed\n"
	wantStderr := "boilerplate stderr:pipeline-input\nterragrunt stderr\n"
	if stdout.String() != wantStdout || stderr.String() != wantStderr {
		t.Fatalf("streamed output = %q/%q, want %q/%q", stdout.String(), stderr.String(), wantStdout, wantStderr)
	}
	if result.Stdout != "boilerplate stdout:pipeline-input\nterragrunt stdout\n" || result.Stderr != wantStderr {
		t.Fatalf("captured result output = %q/%q", result.Stdout, result.Stderr)
	}
	if strings.Count(stdout.String(), "boilerplate stdout:") != 1 || strings.Count(stderr.String(), "boilerplate stderr:") != 1 {
		t.Fatal("child output was duplicated")
	}
}

func TestTerragruntInitPreservesRealToolExitStatusAndOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell process fixture is POSIX-specific")
	}
	workdir := fixture(t, ".iac")
	boilerplate := shellExecutable(t, "boilerplate", `printf 'boilerplate stdout\n'
printf 'boilerplate stderr\n' >&2`)
	terragrunt := shellExecutable(t, "terragrunt", `printf 'terragrunt stdout\n'
printf 'terragrunt stderr\n' >&2
exit 23`)
	var stdout, stderr bytes.Buffer
	runner := mustRunner(t, Options{
		WorkDir: workdir,
		Stdout:  &stdout,
		Stderr:  &stderr,
		ToolPaths: map[string]string{
			"boilerplate": boilerplate,
			"terragrunt":  terragrunt,
		},
		NoInstallTools: true,
	})

	_, err := runner.Run(context.Background(), "init", nil)
	if err == nil {
		t.Fatal("failing Terragrunt unexpectedly succeeded")
	}
	var projectErr *Error
	if !errors.As(err, &projectErr) || projectErr.ExitStatus != 23 {
		t.Fatalf("project error = %+v, want exit status 23", err)
	}
	if projectErr.Stdout != "terragrunt stdout\n" || projectErr.Stderr != "terragrunt stderr\n" {
		t.Fatalf("project error output = %q/%q", projectErr.Stdout, projectErr.Stderr)
	}
	if stdout.String() != "boilerplate stdout\nterragrunt stdout\n" || stderr.String() != "boilerplate stderr\nterragrunt stderr\n" {
		t.Fatalf("streamed failure output = %q/%q", stdout.String(), stderr.String())
	}
}

func TestJSONExecutionDoesNotStreamChildOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell process fixture is POSIX-specific")
	}
	var stdout, stderr bytes.Buffer
	workdir := t.TempDir()
	tool := shellExecutable(t, "json-tool", `printf 'child stdout\n'
printf 'child stderr\n' >&2`)
	runner := mustRunner(t, Options{
		WorkDir: workdir,
		JSON:    true,
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	execution, err := runner.executeTool(context.Background(), ToolCall{ResolvedExecutable: tool, WorkingDirectory: workdir})
	if err != nil {
		t.Fatal(err)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("JSON execution leaked child output: %q/%q", stdout.String(), stderr.String())
	}
	if execution.Stdout != "child stdout\n" || execution.Stderr != "child stderr\n" {
		t.Fatalf("captured child output = %+v", execution)
	}
}

func TestTerraformPipelineAndTerragruntConfirmation(t *testing.T) {
	workdir := fixture(t, ".terraform-module")
	terraform := executable(t, "terraform")
	called := []ToolCall{}
	runner := mustRunner(t, Options{WorkDir: workdir, ToolPaths: map[string]string{"terraform": terraform}, NoInstallTools: true, Engine: "terraform", ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
		called = append(called, call)
		return ToolExecution{}, nil
	}})
	if _, err := runner.Run(context.Background(), "format", nil); err != nil {
		t.Fatal(err)
	}
	if len(called) != 1 || called[0].ToolName != "terraform" || strings.Join(called[0].Arguments, " ") != "fmt" {
		t.Fatalf("terraform calls = %+v", called)
	}

	terragruntDir := fixture(t, ".iac")
	terragrunt := executable(t, "terragrunt")
	terragruntRunner := mustRunner(t, Options{WorkDir: terragruntDir, ToolPaths: map[string]string{"terragrunt": terragrunt}, NoInstallTools: true})
	if _, err := terragruntRunner.Run(context.Background(), "clean", nil); err == nil || codeOf(err) != "project_confirmation_required" {
		t.Fatalf("confirmation error = %v", err)
	}
	if err := os.Mkdir(filepath.Join(terragruntDir, ".terraform"), 0o755); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(terragruntDir, "nested", ".terragrunt-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"tfplan.out", "plan.tfplan", ".terraform.lock.hcl"} {
		fullPath := filepath.Join(terragruntDir, "nested", path)
		if err := os.WriteFile(fullPath, []byte("generated"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	terragruntRunner.Opts.Yes = true
	if _, err := terragruntRunner.Run(context.Background(), "clean", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(terragruntDir, ".terraform")); err != nil {
		t.Fatalf("non-target Terraform directory was removed, err=%v", err)
	}
	if _, err := os.Stat(cacheDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Terragrunt cache still exists, err=%v", err)
	}
	for _, path := range []string{"tfplan.out", "plan.tfplan", ".terraform.lock.hcl"} {
		if _, err := os.Stat(filepath.Join(terragruntDir, "nested", path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("generated path %s still exists, err=%v", path, err)
		}
	}
}

func TestApplicationInitUsesEachTemplatePipeline(t *testing.T) {
	cases := map[string][]string{
		"androidsdk": {"repository-owner"},
		"docker":     {"repository-owner", "gitversion-major", "package-name", "package-version"},
		"dotnet":     {"repository-owner", "gitversion-major", "preflight-dotnet-init", "rename-solution", "rename-main-project", "rename-test-project", "rename-integration-project", "rename-main-project-file", "rename-test-project-file", "rename-integration-project-file", "dotnet-project-path", "dotnet-assembly-name", "dotnet-assembly-version", "dotnet-version", "dotnet-test-reference", "dotnet-integration-reference", "rewrite-solution"},
		"flutter":    {"repository-owner", "gitversion-full", "flutter-name", "flutter-version"},
		"go":         {"repository-owner", "remove-go-module", "go-mod-init", "go-mod-tidy", "rewrite-go-imports"},
		"java":       {"repository-owner", "gitversion-major", "maven-artifact", "maven-version"},
		"node":       {"repository-owner", "gitversion-major", "package-name", "package-version"},
		"python":     {"repository-owner", "gitversion-major", "python-metadata"},
		"rust":       {"repository-owner", "rust-metadata", "rewrite-rust-imports"},
		"xcode":      {"repository-owner"},
	}
	for profile, wantIDs := range cases {
		t.Run(profile, func(t *testing.T) {
			workdir := fixture(t, markerForProfile(t, profile))
			runner := mustRunner(t, Options{WorkDir: workdir})
			_, plan, err := runner.Plan("init", nil)
			if err != nil {
				t.Fatal(err)
			}
			gotIDs := make([]string, len(plan.Steps))
			for i, step := range plan.Steps {
				gotIDs[i] = step.ID
				if step.Call != nil && (step.Call.ToolName == "boilerplate" || step.Call.ToolName == "terraform" || step.Call.ToolName == "tofu" || step.Call.ToolName == "terragrunt") {
					t.Fatalf("application init unexpectedly dispatches infrastructure tool: %+v", step.Call)
				}
				if step.Call != nil && step.Call.ToolName == "yq" {
					t.Fatalf("application init still dispatches external yq: %+v", step.Call)
				}
			}
			if strings.Join(gotIDs, ",") != strings.Join(wantIDs, ",") {
				t.Fatalf("steps = %v, want %v", gotIDs, wantIDs)
			}
		})
	}
}

func TestApplicationInitExecutesCapturedValuesAndNativeSteps(t *testing.T) {
	workdir := fixture(t, ".docker")
	if err := os.WriteFile(filepath.Join(workdir, "package.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := []ToolCall{}
	project := filepath.Base(workdir)
	runner := mustRunner(t, Options{
		WorkDir: workdir, AllowNetwork: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion")},
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			calls = append(calls, call)
			switch call.ToolName {
			case "gh":
				return ToolExecution{Stdout: "cloudopsworks\n"}, nil
			case "gitversion":
				return ToolExecution{Stdout: "1.2.3\n"}, nil
			default:
				return ToolExecution{}, nil
			}
		},
	})
	result, err := runner.Run(context.Background(), "init", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].ToolName != "gh" || calls[1].ToolName != "gitversion" {
		t.Fatalf("calls = %+v", calls)
	}
	packageJSON := string(mustRead(t, filepath.Join(workdir, "package.json")))
	if !strings.Contains(packageJSON, `"name":"@cloudopsworks/`+project+`"`) || !strings.Contains(packageJSON, `"version":"1.2.3"`) {
		t.Fatalf("native metadata update = %q", packageJSON)
	}
	if len(result.Steps) != 4 || len(result.Calls) != 2 {
		t.Fatalf("result pipeline = %+v", result)
	}
}

func TestDotnetInitUsesModernConfigAndPreflightsBeforeMutation(t *testing.T) {
	t.Run("repository-shaped scaffold", func(t *testing.T) {
		workdir := dotnetTemplateFixture(t)
		runner := dotnetRunner(t, workdir, "2.4.6\n")
		if _, err := runner.Run(context.Background(), "init", nil); err != nil {
			t.Fatal(err)
		}

		project := "PaymentsApi"
		for _, relative := range []string{
			project + ".sln",
			project + "/" + project + ".csproj",
			project + ".Tests/" + project + ".Tests.csproj",
			project + ".Tests.Integration/" + project + ".Tests.Integration.csproj",
		} {
			if _, err := os.Stat(filepath.Join(workdir, relative)); err != nil {
				t.Fatalf("initialized path %s: %v", relative, err)
			}
		}
		global := string(mustRead(t, filepath.Join(workdir, ".cloudopsworks", "vars", "inputs-global.yaml")))
		if !strings.Contains(global, "project_path: PaymentsApi") {
			t.Fatalf("modern global config was not updated: %q", global)
		}
		mainProject := string(mustRead(t, filepath.Join(workdir, project, project+".csproj")))
		for _, want := range []string{"<AssemblyName>PaymentsApi</AssemblyName>", "<AssemblyVersion>2.4.6</AssemblyVersion>", "<Version>2.4.6</Version>"} {
			if !strings.Contains(mainProject, want) {
				t.Fatalf("main project missing %q: %s", want, mainProject)
			}
		}
	})

	t.Run("missing config leaves legacy layout untouched", func(t *testing.T) {
		workdir := dotnetTemplateFixture(t)
		if err := os.Remove(filepath.Join(workdir, ".cloudopsworks", "vars", "inputs-global.yaml")); err != nil {
			t.Fatal(err)
		}
		runner := dotnetRunner(t, workdir, "2.4.6\n")
		if _, err := runner.Run(context.Background(), "init", nil); err == nil || codeOf(err) != "project_operation_failed" {
			t.Fatalf("init error = %v", err)
		}
		for _, relative := range []string{"HelloWorldApi.sln", "HelloWorldApi", "HelloWorldApi.Tests", "HelloWorldApi.Tests.Integration"} {
			if _, err := os.Stat(filepath.Join(workdir, relative)); err != nil {
				t.Fatalf("legacy source %s was mutated: %v", relative, err)
			}
		}
		for _, relative := range []string{"PaymentsApi.sln", "PaymentsApi", "PaymentsApi.Tests", "PaymentsApi.Tests.Integration"} {
			if _, err := os.Stat(filepath.Join(workdir, relative)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("target %s exists after failed preflight: %v", relative, err)
			}
		}
	})

	for _, tc := range []struct {
		name    string
		path    string
		old     string
		replace string
	}{
		{name: "missing config selector", path: ".cloudopsworks/vars/inputs-global.yaml", old: "project_path: HelloWorldApi", replace: "other: HelloWorldApi"},
		{name: "duplicate config selector", path: ".cloudopsworks/vars/inputs-global.yaml", old: "project_path: HelloWorldApi", replace: "project_path: HelloWorldApi\n  project_path: OtherApi"},
		{name: "missing assembly name", path: "HelloWorldApi/HelloWorldApi.csproj", old: "<AssemblyName>HelloWorldApi</AssemblyName>", replace: ""},
		{name: "missing version", path: "HelloWorldApi/HelloWorldApi.csproj", old: "<Version>1.0.1</Version>", replace: ""},
		{name: "missing assembly version", path: "HelloWorldApi/HelloWorldApi.csproj", old: "<AssemblyVersion>1.0.0</AssemblyVersion>", replace: ""},
		{name: "missing test project reference", path: "HelloWorldApi.Tests/HelloWorldApi.Tests.csproj", old: "<ProjectReference Include=\"../HelloWorldApi/HelloWorldApi.csproj\"></ProjectReference>", replace: ""},
		{name: "duplicate test project reference", path: "HelloWorldApi.Tests/HelloWorldApi.Tests.csproj", old: "<ProjectReference Include=\"../HelloWorldApi/HelloWorldApi.csproj\"></ProjectReference>", replace: "<ProjectReference Include=\"../HelloWorldApi/HelloWorldApi.csproj\"></ProjectReference><ProjectReference Include=\"../Other/Other.csproj\"></ProjectReference>"},
		{name: "stale solution with misleading comment", path: "HelloWorldApi.sln", old: `= "HelloWorldApi", "HelloWorldApi\HelloWorldApi.csproj",`, replace: "= \"StaleTemplate\", \"StaleTemplate\\StaleTemplate.csproj\",\n# = \"HelloWorldApi\", \"HelloWorldApi\\HelloWorldApi.csproj\","},
	} {
		t.Run(tc.name+" leaves legacy layout untouched", func(t *testing.T) {
			workdir := dotnetTemplateFixture(t)
			path := filepath.Join(workdir, filepath.FromSlash(tc.path))
			before := string(mustRead(t, path))
			if !strings.Contains(before, tc.old) {
				t.Fatalf("fixture %s does not contain %q", tc.path, tc.old)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(before, tc.old, tc.replace, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			legacyFiles := map[string][]byte{}
			for _, relative := range []string{
				"HelloWorldApi.sln",
				"HelloWorldApi/HelloWorldApi.csproj",
				"HelloWorldApi.Tests/HelloWorldApi.Tests.csproj",
				"HelloWorldApi.Tests.Integration/HelloWorldApi.Tests.Integration.csproj",
				".cloudopsworks/vars/inputs-global.yaml",
			} {
				legacyFiles[relative] = mustRead(t, filepath.Join(workdir, filepath.FromSlash(relative)))
			}

			runner := dotnetRunner(t, workdir, "2.4.6\n")
			if _, err := runner.Run(context.Background(), "init", nil); err == nil || codeOf(err) != "project_operation_failed" {
				t.Fatalf("init error = %v", err)
			}
			for relative, want := range legacyFiles {
				if got := mustRead(t, filepath.Join(workdir, filepath.FromSlash(relative))); !bytes.Equal(got, want) {
					t.Fatalf("legacy file %s was mutated", relative)
				}
			}
			for _, relative := range []string{"PaymentsApi.sln", "PaymentsApi", "PaymentsApi.Tests", "PaymentsApi.Tests.Integration"} {
				if _, err := os.Stat(filepath.Join(workdir, relative)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("target %s exists after failed preflight: %v", relative, err)
				}
			}
		})
	}
}

func TestDotnetVersionUpdatesNestedMainProjectWithMakeParity(t *testing.T) {
	for _, tc := range []struct {
		name            string
		gitVersion      string
		tag             string
		wantVersion     string
		wantAssembly    string
		wantVersionFile string
	}{
		{name: "untagged full semver", gitVersion: `{"FullSemVer":"2.4.6-beta.3+17","MajorMinorPatch":"2.4.6"}`, wantVersion: "2.4.6-beta.3-17", wantAssembly: "2.4.6", wantVersionFile: "2.4.6-beta.3-17\n"},
		{name: "tagged prerelease", gitVersion: `{"FullSemVer":"9.9.9","MajorMinorPatch":"9.9.9"}`, tag: "v3.1.4-beta.2+deploy-prod", wantVersion: "3.1.4-beta.2", wantAssembly: "3.1.4", wantVersionFile: "3.1.4-beta.2\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := initializedDotnetFixture(t)
			if tc.tag != "" {
				initializeGitRepository(t, workdir)
				runGit(t, workdir, "tag", tc.tag)
			}
			runner := mustRunner(t, Options{
				WorkDir: workdir, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
				ExecuteTool: func(_ context.Context, _ ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: tc.gitVersion}, nil
				},
			})
			if _, err := runner.Run(context.Background(), "version", nil); err != nil {
				t.Fatal(err)
			}
			if got := string(mustRead(t, filepath.Join(workdir, "VERSION"))); got != tc.wantVersionFile {
				t.Fatalf("VERSION = %q, want %q", got, tc.wantVersionFile)
			}
			project := string(mustRead(t, filepath.Join(workdir, "PaymentsApi", "PaymentsApi.csproj")))
			for _, want := range []string{"<Version>" + tc.wantVersion + "</Version>", "<AssemblyVersion>" + tc.wantAssembly + "</AssemblyVersion>"} {
				if !strings.Contains(project, want) {
					t.Fatalf("nested main project missing %q: %s", want, project)
				}
			}
		})
	}
}

func TestDotnetVersionRequiresNestedProjectMetadataBeforeWritingVersion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, string)
	}{
		{
			name: "missing nested project",
			mutate: func(t *testing.T, workdir string) {
				if err := os.Remove(filepath.Join(workdir, "PaymentsApi", "PaymentsApi.csproj")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "missing version selector",
			mutate: func(t *testing.T, workdir string) {
				replaceFileText(t, filepath.Join(workdir, "PaymentsApi", "PaymentsApi.csproj"), "<Version>1.0.1</Version>", "")
			},
		},
		{
			name: "missing assembly version selector",
			mutate: func(t *testing.T, workdir string) {
				replaceFileText(t, filepath.Join(workdir, "PaymentsApi", "PaymentsApi.csproj"), "<AssemblyVersion>1.0.0</AssemblyVersion>", "")
			},
		},
		{
			name: "duplicate version selector",
			mutate: func(t *testing.T, workdir string) {
				replaceFileText(t, filepath.Join(workdir, "PaymentsApi", "PaymentsApi.csproj"), "<Version>1.0.1</Version>", "<Version>1.0.1</Version><Version>7.7.7</Version>")
			},
		},
		{
			name: "root solution is not a regular file",
			mutate: func(t *testing.T, workdir string) {
				path := filepath.Join(workdir, "PaymentsApi.sln")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := initializedDotnetFixture(t)
			tc.mutate(t, workdir)
			projectPath := filepath.Join(workdir, "PaymentsApi", "PaymentsApi.csproj")
			projectBefore, projectErr := os.ReadFile(projectPath)
			runner := mustRunner(t, Options{
				WorkDir: workdir, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
				ExecuteTool: func(_ context.Context, _ ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: `{"FullSemVer":"2.4.6-beta.3+17","MajorMinorPatch":"2.4.6"}`}, nil
				},
			})
			if _, err := runner.Run(context.Background(), "version", nil); err == nil || codeOf(err) != "project_operation_failed" {
				t.Fatalf("version error = %v", err)
			}
			if _, err := os.Stat(filepath.Join(workdir, "VERSION")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("VERSION was written after failed preflight: %v", err)
			}
			projectAfter, afterErr := os.ReadFile(projectPath)
			if !errors.Is(projectErr, os.ErrNotExist) {
				if afterErr != nil || !bytes.Equal(projectAfter, projectBefore) {
					t.Fatalf("nested project was mutated: beforeErr=%v afterErr=%v", projectErr, afterErr)
				}
			} else if !errors.Is(afterErr, os.ErrNotExist) {
				t.Fatalf("missing nested project was created: %v", afterErr)
			}
		})
	}
}

func replaceFileText(t *testing.T, path, old, replacement string) {
	t.Helper()
	contents := string(mustRead(t, path))
	if !strings.Contains(contents, old) {
		t.Fatalf("fixture %s does not contain %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(contents, old, replacement, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestApplicationInitGitVersionFailuresReplayCapture(t *testing.T) {
	cases := []struct {
		name      string
		profile   string
		execution ToolExecution
	}{
		{name: "major non-zero exit", profile: "docker", execution: ToolExecution{Stdout: "stdout\n", Stderr: "stderr\n", ExitStatus: 5}},
		{name: "full capture parse failure", profile: "flutter", execution: ToolExecution{Stdout: "\n", Stderr: "stderr\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workdir := fixture(t, markerForProfile(t, tc.profile))
			var terminal bytes.Buffer
			runner := mustRunner(t, Options{
				WorkDir: workdir, AllowNetwork: true, NoInstallTools: true, Stdout: &terminal, Stderr: &terminal,
				ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion")},
				ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
					if call.ToolName == "gh" {
						return ToolExecution{Stdout: "owner\n"}, nil
					}
					if !call.SuppressOutput {
						t.Fatalf("GitVersion call is not output-suppressed: %+v", call)
					}
					return tc.execution, nil
				},
			})
			_, err := runner.Run(context.Background(), "init", nil)
			if err == nil {
				t.Fatal("init unexpectedly succeeded")
			}
			if got, want := terminal.String(), "owner\n"+tc.execution.Stderr+tc.execution.Stdout; got != want {
				t.Fatalf("terminal output = %q, want %q", got, want)
			}
			var projectErr *Error
			if !errors.As(err, &projectErr) || projectErr.Stdout != tc.execution.Stdout || projectErr.Stderr != tc.execution.Stderr {
				t.Fatalf("error did not preserve capture: %+v", err)
			}
		})
	}
}

func TestJavaInitUpdatesOnlyMavenProjectMetadata(t *testing.T) {
	workdir := fixture(t, ".java")
	pom := `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <parent><groupId>example</groupId><version>9.9.9</version></parent>
  <artifactId>template</artifactId>
  <version>0.1.0</version>
  <dependencies><dependency><version>8.8.8</version></dependency></dependencies>
  <build><plugins><plugin><version>7.7.7</version></plugin></plugins></build>
</project>
`
	if err := os.WriteFile(filepath.Join(workdir, "pom.xml"), []byte(pom), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := mustRunner(t, Options{
		WorkDir: workdir, AllowNetwork: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion")},
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			if call.ToolName == "gh" {
				return ToolExecution{Stdout: "cloudopsworks\n"}, nil
			}
			return ToolExecution{Stdout: "1.2.3\n"}, nil
		},
	})
	if _, err := runner.Run(context.Background(), "init", nil); err != nil {
		t.Fatal(err)
	}
	updated := string(mustRead(t, filepath.Join(workdir, "pom.xml")))
	project := filepath.Base(workdir)
	for _, want := range []string{
		"<artifactId>" + project + "</artifactId>",
		"<version>1.2.3-SNAPSHOT</version>",
		"<parent><groupId>example</groupId><version>9.9.9</version></parent>",
		"<version>8.8.8</version>",
		"<version>7.7.7</version>",
	} {
		if !strings.Contains(updated, want) {
			t.Fatalf("pom.xml missing %q after native init: %s", want, updated)
		}
	}
}

func TestApplicationInitEnforcesTheTemplateNetworkStep(t *testing.T) {
	called := false
	runner := mustRunner(t, Options{
		WorkDir: fixture(t, ".android"), NoInstallTools: true,
		ExecuteTool: func(_ context.Context, _ ToolCall) (ToolExecution, error) {
			called = true
			return ToolExecution{}, nil
		},
	})
	_, err := runner.Run(context.Background(), "init", nil)
	if err == nil || codeOf(err) != "project_network_not_allowed" || called {
		t.Fatalf("network policy error = %v, called=%v", err, called)
	}
}

func TestGoInitRunsTypedGoCommandsAndRewritesSources(t *testing.T) {
	workdir := fixture(t, ".golang")
	if err := os.WriteFile(filepath.Join(workdir, "go.mod"), []byte("module hello-service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(workdir, "main.go")
	if err := os.WriteFile(source, []byte("package main\nimport _ \"hello-service/internal\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := []ToolCall{}
	runner := mustRunner(t, Options{
		WorkDir: workdir, AllowNetwork: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion"), "go": executable(t, "go")},
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			calls = append(calls, call)
			if call.ToolName == "gh" {
				return ToolExecution{Stdout: "cloudopsworks\n"}, nil
			}
			return ToolExecution{}, nil
		},
	})
	if _, err := runner.Run(context.Background(), "init", nil); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[1].ToolName != "go" || strings.Join(calls[1].Arguments, " ") != "mod init "+filepath.Base(workdir) || strings.Join(calls[2].Arguments, " ") != "mod tidy" {
		t.Fatalf("go calls = %+v", calls)
	}
	if _, err := os.Stat(filepath.Join(workdir, "go.mod")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("go.mod was not removed, err=%v", err)
	}
	if got := string(mustRead(t, source)); !strings.Contains(got, filepath.Base(workdir)+"/internal") {
		t.Fatalf("source was not rewritten: %q", got)
	}
}

func TestPythonAndRustInitUseNativeMetadataActions(t *testing.T) {
	pythonDir := fixture(t, ".python")
	if err := os.WriteFile(filepath.Join(pythonDir, "pyproject.toml"), []byte("[project]\nname = \"template\"\nversion = \"0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pythonRunner := mustRunner(t, Options{
		WorkDir: pythonDir, AllowNetwork: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion")},
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			if call.ToolName == "gh" {
				return ToolExecution{Stdout: "cloudopsworks\n"}, nil
			}
			return ToolExecution{Stdout: "1.2.3\n"}, nil
		},
	})
	if _, err := pythonRunner.Run(context.Background(), "init", nil); err != nil {
		t.Fatal(err)
	}
	pythonMetadata := string(mustRead(t, filepath.Join(pythonDir, "pyproject.toml")))
	if !strings.Contains(pythonMetadata, "name = \""+filepath.Base(pythonDir)+"\"") || !strings.Contains(pythonMetadata, "version = \"1.2.3\"") {
		t.Fatalf("python metadata = %q", pythonMetadata)
	}

	rustDir := fixture(t, ".rust")
	if err := os.WriteFile(filepath.Join(rustDir, "Cargo.toml"), []byte("[package]\nname = \"hello-api\"\nversion = \"0.1.0\"\n\n[[bin]]\nname = \"hello-api\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rustSource := filepath.Join(rustDir, "main.rs")
	if err := os.WriteFile(rustSource, []byte("fn main() { hello_api::run(); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rustRunner := mustRunner(t, Options{
		WorkDir: rustDir, AllowNetwork: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion")},
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			if call.ToolName == "gh" {
				return ToolExecution{Stdout: "cloudopsworks\n"}, nil
			}
			return ToolExecution{}, nil
		},
	})
	if _, err := rustRunner.Run(context.Background(), "init", nil); err != nil {
		t.Fatal(err)
	}
	rustMetadata := string(mustRead(t, filepath.Join(rustDir, "Cargo.toml")))
	if !strings.Contains(rustMetadata, "name = \""+filepath.Base(rustDir)+"\"") || !strings.Contains(string(mustRead(t, rustSource)), strings.ReplaceAll(filepath.Base(rustDir), "-", "_")+"::") {
		t.Fatalf("rust metadata/source = %q / %q", rustMetadata, string(mustRead(t, rustSource)))
	}
}

func TestApplicationInitRejectsSymlinkedMetadataOutsideWorkdir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink permissions vary on Windows")
	}
	workdir := fixture(t, ".python")
	external := filepath.Join(t.TempDir(), "pyproject.toml")
	original := "[project]\nname = \"external\"\nversion = \"0.1.0\"\n"
	if err := os.WriteFile(external, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(workdir, "pyproject.toml")); err != nil {
		t.Fatal(err)
	}
	runner := mustRunner(t, Options{
		WorkDir: workdir, AllowNetwork: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion")},
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			if call.ToolName == "gh" {
				return ToolExecution{Stdout: "cloudopsworks\n"}, nil
			}
			return ToolExecution{Stdout: "1.2.3\n"}, nil
		},
	})
	if _, err := runner.Run(context.Background(), "init", nil); err == nil || codeOf(err) != "project_operation_failed" {
		t.Fatalf("symlinked metadata error = %v", err)
	}
	if got := string(mustRead(t, external)); got != original {
		t.Fatalf("external metadata was modified: %q", got)
	}
}

func TestTerraformAndTerragruntInitUseTemplateBodies(t *testing.T) {
	terraformDir := fixture(t, ".terraform-module")
	tempProvider := filepath.Join(terraformDir, "provider.temp.tf")
	if err := os.WriteFile(tempProvider, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	boilerplate := executable(t, "boilerplate")
	terraformCalls := []ToolCall{}
	runner := mustRunner(t, Options{WorkDir: terraformDir, ToolPaths: map[string]string{"boilerplate": boilerplate, "git": executable(t, "git")}, NoInstallTools: true, ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
		terraformCalls = append(terraformCalls, call)
		return ToolExecution{}, nil
	}})
	if _, err := runner.Run(context.Background(), "init", []string{"aws"}); err != nil {
		t.Fatal(err)
	}
	if len(terraformCalls) != 2 || terraformCalls[0].ToolName != "boilerplate" || terraformCalls[1].ToolName != "git" || contains(terraformCalls[0].Arguments, "init") || contains(terraformCalls[0].Arguments, "tofu") || contains(terraformCalls[0].Arguments, "terraform") || !contains(terraformCalls[1].Arguments, ".cloudopsworks/.provider") {
		t.Fatalf("terraform init calls = %+v", terraformCalls)
	}
	if _, err := os.Stat(tempProvider); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provider temp file remains, err=%v", err)
	}

	terragruntDir := fixture(t, ".iac")
	for _, path := range []string{".inputs", ".inputs_mod", ".cloudopsworks/.inputs_cicd", ".inputs_state"} {
		full := filepath.Join(terragruntDir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("inputs"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	terragruntCalls := []ToolCall{}
	terragruntRunner := mustRunner(t, Options{WorkDir: terragruntDir, ToolPaths: map[string]string{"boilerplate": boilerplate, "terragrunt": executable(t, "terragrunt")}, NoInstallTools: true, ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
		terragruntCalls = append(terragruntCalls, call)
		return ToolExecution{}, nil
	}})
	if _, err := terragruntRunner.Run(context.Background(), "init", nil); err != nil {
		t.Fatal(err)
	}
	if len(terragruntCalls) != 2 || terragruntCalls[0].ToolName != "boilerplate" || strings.Join(terragruntCalls[0].Arguments, " ") != strings.Join([]string{"--template-url", ".cloudopsworks/boilerplate/main", "--output-folder", ".", "--var-file=.inputs", "--var-file=.inputs_mod", "--var-file=.cloudopsworks/.inputs_cicd", "--var-file=.inputs_state", "--var=iac_project=" + filepath.Base(terragruntDir), "--disable-dependency-prompt"}, " ") || strings.Join(terragruntCalls[1].Arguments, " ") != "hcl format --exclude-dir .cloudopsworks" {
		t.Fatalf("terragrunt init calls = %+v", terragruntCalls)
	}
}

func TestTerragruntInitStopsBeforeFormattingWhenBoilerplateFails(t *testing.T) {
	workdir := fixture(t, ".iac")
	calls := []ToolCall{}
	runner := mustRunner(t, Options{WorkDir: workdir, ToolPaths: map[string]string{"boilerplate": executable(t, "boilerplate"), "terragrunt": executable(t, "terragrunt")}, NoInstallTools: true, ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
		calls = append(calls, call)
		if call.ToolName == "boilerplate" {
			return ToolExecution{ExitStatus: 9, Stderr: "render failed"}, nil
		}
		return ToolExecution{}, nil
	}})
	_, err := runner.Run(context.Background(), "init", nil)
	if err == nil || codeOf(err) != "project_operation_failed" {
		t.Fatalf("failure = %v", err)
	}
	if len(calls) != 1 || calls[0].ToolName != "boilerplate" {
		t.Fatalf("calls after failure = %+v", calls)
	}
}

func TestAutoEngineDefaultsToOpenTofu(t *testing.T) {
	pathDir := t.TempDir()
	t.Setenv("PATH", pathDir)
	provisioner, err := toolspkg.NewProvisioner(toolspkg.Options{ToolsDir: t.TempDir(), WorkDir: t.TempDir(), SkipInstall: true})
	if err != nil {
		t.Fatal(err)
	}
	runner := mustRunner(t, Options{WorkDir: fixture(t, ".terraform-module"), NoInstallTools: true, Engine: "auto"})
	got, err := runner.selectEngine(provisioner)
	if err != nil || got != "tofu" {
		t.Fatalf("default engine = %q, err=%v", got, err)
	}
	defaultRunner := mustRunner(t, Options{WorkDir: fixture(t, ".terraform-module")})
	if defaultRunner.Opts.Engine != "tofu" {
		t.Fatalf("runner default engine = %q, want tofu", defaultRunner.Opts.Engine)
	}
}

func fixture(t *testing.T, marker string) string {
	t.Helper()
	workdir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workdir, ".cloudopsworks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, ".cloudopsworks", marker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return workdir
}

func dotnetTemplateFixture(t *testing.T) string {
	t.Helper()
	workdir := filepath.Join(t.TempDir(), "payments-api")
	for _, dir := range []string{
		filepath.Join(workdir, ".cloudopsworks", "vars"),
		filepath.Join(workdir, "HelloWorldApi"),
		filepath.Join(workdir, "HelloWorldApi.Tests"),
		filepath.Join(workdir, "HelloWorldApi.Tests.Integration"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		".cloudopsworks/.dotnet":                 "",
		".cloudopsworks/vars/inputs-global.yaml": "dotnet:\n  project_path: HelloWorldApi\n",
		"HelloWorldApi.sln": "Microsoft Visual Studio Solution File, Format Version 12.00\n" +
			"Project(\"{TYPE}\") = \"HelloWorldApi\", \"HelloWorldApi\\HelloWorldApi.csproj\", \"{MAIN}\"\nEndProject\n" +
			"Project(\"{TYPE}\") = \"HelloWorldApi.Tests\", \"HelloWorldApi.Tests\\HelloWorldApi.Tests.csproj\", \"{TEST}\"\nEndProject\n" +
			"Project(\"{TYPE}\") = \"HelloWorldApi.Tests.Integration\", \"HelloWorldApi.Tests.Integration\\HelloWorldApi.Tests.Integration.csproj\", \"{INTEGRATION}\"\nEndProject\n",
		"HelloWorldApi/HelloWorldApi.csproj":                                     "<Project><PropertyGroup><AssemblyName>HelloWorldApi</AssemblyName><Version>1.0.1</Version><AssemblyVersion>1.0.0</AssemblyVersion></PropertyGroup></Project>\n",
		"HelloWorldApi.Tests/HelloWorldApi.Tests.csproj":                         "<Project><ItemGroup></ItemGroup><ItemGroup><ProjectReference Include=\"../HelloWorldApi/HelloWorldApi.csproj\"></ProjectReference></ItemGroup></Project>\n",
		"HelloWorldApi.Tests.Integration/HelloWorldApi.Tests.Integration.csproj": "<Project><ItemGroup></ItemGroup><ItemGroup><ProjectReference Include=\"../HelloWorldApi/HelloWorldApi.csproj\"></ProjectReference></ItemGroup></Project>\n",
	}
	for relative, contents := range files {
		path := filepath.Join(workdir, filepath.FromSlash(relative))
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return workdir
}

func initializedDotnetFixture(t *testing.T) string {
	t.Helper()
	workdir := filepath.Join(t.TempDir(), "payments-api")
	if err := os.MkdirAll(filepath.Join(workdir, ".cloudopsworks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workdir, "PaymentsApi"), 0o755); err != nil {
		t.Fatal(err)
	}
	for relative, contents := range map[string]string{
		".cloudopsworks/.dotnet":         "",
		"PaymentsApi.sln":                "Project = PaymentsApi\n",
		"PaymentsApi/PaymentsApi.csproj": "<Project><PropertyGroup><AssemblyName>PaymentsApi</AssemblyName><Version>1.0.1</Version><AssemblyVersion>1.0.0</AssemblyVersion></PropertyGroup></Project>\n",
	} {
		if err := os.WriteFile(filepath.Join(workdir, filepath.FromSlash(relative)), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return workdir
}

func dotnetRunner(t *testing.T, workdir, gitVersion string) *Runner {
	t.Helper()
	return mustRunner(t, Options{
		WorkDir: workdir, AllowNetwork: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gh": executable(t, "gh"), "gitversion": executable(t, "gitversion")},
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			switch call.ToolName {
			case "gh":
				return ToolExecution{Stdout: "cloudopsworks\n"}, nil
			case "gitversion":
				return ToolExecution{Stdout: gitVersion}, nil
			default:
				return ToolExecution{}, nil
			}
		},
	})
}

func markerForProfile(t *testing.T, profileID string) string {
	t.Helper()
	profile, ok := DefaultRegistry().Profile(profileID)
	if !ok {
		t.Fatalf("profile %s missing", profileID)
	}
	return profile.Markers[0].Name
}

func executable(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func shellExecutable(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	contents := "#!/bin/sh\nset -eu\n" + body + "\n"
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func initializeGitRepository(t *testing.T, workdir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required to test exact-HEAD tag detection")
	}
	runGit(t, workdir, "init")
	runGit(t, workdir, "config", "user.email", "project-test@example.invalid")
	runGit(t, workdir, "config", "user.name", "Project test")
	runGit(t, workdir, "add", ".")
	runGit(t, workdir, "commit", "-m", "initial project")
}

func runGit(t *testing.T, workdir string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", arguments...)
	command.Dir = workdir
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}
}

func gitOutput(t *testing.T, workdir string, arguments ...string) string {
	t.Helper()
	command := exec.Command("git", arguments...)
	command.Dir = workdir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

func mustRunner(t *testing.T, opts Options) *Runner {
	t.Helper()
	runner, err := NewRunner(opts)
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func codeOf(err error) string {
	var projectErr *Error
	if errors.As(err, &projectErr) {
		return projectErr.Code
	}
	return ""
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func flagNamed(values []FlagDefinition, want string) bool {
	for _, value := range values {
		if value.Name == want {
			return true
		}
	}
	return false
}

func TestVersionDryRunPreviewsChangesWithoutMutation(t *testing.T) {
	workdir := fixture(t, ".node")
	packagePath := filepath.Join(workdir, "package.json")
	if err := os.WriteFile(packagePath, []byte("{\n  \"version\": \"0.1.0\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	runner := mustRunner(t, Options{WorkDir: workdir, DryRun: true, Stdout: &stdout, ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, NoInstallTools: true,
		ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
			return ToolExecution{Stdout: `{"FullSemVer":"2.4.6"}`}, nil
		},
	})
	result, err := runner.Run(context.Background(), "version", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Version != "2.4.6" || result.FileChanges == nil || len(*result.FileChanges) != 2 {
		t.Fatalf("preview result = %+v", result)
	}
	if got := string(mustRead(t, packagePath)); got != "{\n  \"version\": \"0.1.0\"\n}\n" {
		t.Fatalf("dry-run mutated metadata: %q", got)
	}
	if _, err := os.Stat(filepath.Join(workdir, "VERSION")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run created VERSION: %v", err)
	}
	if !strings.Contains(stdout.String(), "--- /dev/null\n+++ b/VERSION\n") || strings.Contains(stdout.String(), "DRY-RUN:") {
		t.Fatalf("preview stdout = %q", stdout.String())
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"file_changes"`) || strings.Contains(string(encoded), `"generated_artifacts"`) {
		t.Fatalf("preview JSON = %s", encoded)
	}
}

func TestVersionGenerateWritesGuardedLegacyBlueprintMarker(t *testing.T) {
	workdir := fixture(t, ".golang")
	marker := filepath.Join(workdir, ".cloudopsworks", "_VERSION")
	if err := os.WriteFile(marker, []byte("v5.10.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	var calls []ToolCall
	runner := mustRunner(t, Options{
		WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, Stdout: &stdout, Stderr: &stderr,
		ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
			calls = append(calls, call)
			return ToolExecution{Stdout: `{"MajorMinorPatch":"2.4.6"}`}, nil
		},
	})
	result, err := runner.Run(context.Background(), "version", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Version != "v2.4.6" || result.TagCreated || len(result.GeneratedArtifacts) != 1 || result.GeneratedArtifacts[0] != ".cloudopsworks/_VERSION" {
		t.Fatalf("generate result = %+v", result)
	}
	if got := string(mustRead(t, marker)); got != "v2.4.6\n" {
		t.Fatalf("legacy marker = %q", got)
	}
	if _, err := os.Stat(filepath.Join(workdir, "VERSION")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--generate wrote ordinary VERSION: %v", err)
	}
	if len(calls) != 1 || !contains(calls[0].Arguments, "MajorMinorPatch") || contains(calls[0].Arguments, "tag") || contains(calls[0].Arguments, "push") {
		t.Fatalf("generate GitVersion call = %+v", calls)
	}
	if !strings.Contains(stdout.String(), "Generated guarded upgrade marker v2.4.6 in .cloudopsworks/_VERSION (tag_created=false)") {
		t.Fatalf("generate stdout = %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "WARNING: --generate replaces guarded upgrade marker") {
		t.Fatalf("expected clash warning, got %q", stderr.String())
	}
}

func TestVersionGenerateDryRunDoesNotMutateOrRequireConfirmation(t *testing.T) {
	workdir := fixture(t, ".golang")
	marker := filepath.Join(workdir, ".cloudopsworks", "_VERSION")
	if err := os.WriteFile(marker, []byte("v5.10.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	runner := mustRunner(t, Options{
		WorkDir: workdir, Generate: true, DryRun: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")}, Stdout: &stdout, Stderr: &stderr,
		ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
			return ToolExecution{Stdout: `{"MajorMinorPatch":"2.4.6"}`}, nil
		},
	})
	result, err := runner.Run(context.Background(), "version", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Version != "v2.4.6" || result.FileChanges == nil || len(*result.FileChanges) != 1 || (*result.FileChanges)[0].Path != ".cloudopsworks/_VERSION" {
		t.Fatalf("generate preview = %+v", result)
	}
	if got := string(mustRead(t, marker)); got != "v5.10.2\n" {
		t.Fatalf("dry-run mutated legacy marker: %q", got)
	}
	if !strings.Contains(stdout.String(), "+++ b/.cloudopsworks/_VERSION") || !strings.Contains(stderr.String(), "WARNING:") {
		t.Fatalf("dry-run output = stdout %q stderr %q", stdout.String(), stderr.String())
	}
}

func TestVersionGenerateRequiresCatalogManagedTemplateAndConfirmation(t *testing.T) {
	workdir := fixture(t, ".golang")
	if err := os.WriteFile(filepath.Join(workdir, ".cloudopsworks", "_VERSION"), []byte("v5.10.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := mustRunner(t, Options{WorkDir: workdir, Generate: true})
	if _, err := runner.Run(context.Background(), "version", nil); codeOf(err) != "project_confirmation_required" {
		t.Fatalf("generate without --yes error = %v, code = %q", err, codeOf(err))
	}

	ordinary := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ordinary, ".cloudopsworks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyBlueprintMarkerPath(ordinary); codeOf(err) != "project_version_marker_unsupported" {
		t.Fatalf("ordinary repository marker path error = %v, code = %q", err, codeOf(err))
	}
	ambiguous := t.TempDir()
	for _, relative := range []string{".cloudopsworks/.golang", ".cloudopsworks/.java", ".cloudopsworks/_VERSION"} {
		path := filepath.Join(ambiguous, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("v5.10.2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := legacyBlueprintMarkerPath(ambiguous); codeOf(err) != "project_version_marker_unsupported" {
		t.Fatalf("ambiguous repository marker path error = %v, code = %q", err, codeOf(err))
	}
}

func TestVersionGenerateCreatesMissingModernMarkerForCatalogTemplate(t *testing.T) {
	workdir := fixture(t, ".golang")
	marker := filepath.Join(workdir, ".cloudopsworks", "_VERSION")
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture marker existence = %v", err)
	}
	runner := mustRunner(t, Options{
		WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
		ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
			return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
		},
	})
	result, err := runner.Run(context.Background(), "version", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Version != "v5.10.3" || len(result.GeneratedArtifacts) != 1 || result.GeneratedArtifacts[0] != ".cloudopsworks/_VERSION" {
		t.Fatalf("generate result = %+v", result)
	}
	if got := string(mustRead(t, marker)); got != "v5.10.3\n" {
		t.Fatalf("generated marker = %q", got)
	}
}

func TestVersionGenerateSupportsEveryVersionedCatalogMarker(t *testing.T) {
	catalog, err := repospkg.LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	for _, template := range catalog.Templates {
		if !template.Versioned {
			continue
		}
		template := template
		t.Run(template.Name, func(t *testing.T) {
			workdir := t.TempDir()
			marker := filepath.Join(workdir, ".cloudopsworks", template.Marker)
			if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(marker, []byte("managed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runner := mustRunner(t, Options{
				WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
				ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
				ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
				},
			})
			detection, plan, err := runner.Plan("version", nil)
			if err != nil {
				t.Fatalf("Plan(version --generate) error = %v", err)
			}
			if detection.ProfileID != template.Name || detection.Marker != filepath.ToSlash(filepath.Join(".cloudopsworks", template.Marker)) || plan.Operation != "generate-version" {
				t.Fatalf("generate plan = detection %+v plan %+v", detection, plan)
			}
			result, err := runner.Run(context.Background(), "version", nil)
			if err != nil {
				t.Fatalf("Run(version --generate) error = %v", err)
			}
			if result.Version != "v5.10.3" || len(result.GeneratedArtifacts) != 1 || result.GeneratedArtifacts[0] != ".cloudopsworks/_VERSION" {
				t.Fatalf("generate result = %+v", result)
			}
		})
	}
}

func TestVersionGenerateSupportsBaseBlueprintMarkerWithoutCatalogEntry(t *testing.T) {
	for _, layout := range []string{".cloudopsworks", ".github"} {
		t.Run(layout, func(t *testing.T) {
			workdir := t.TempDir()
			markerDir := filepath.Join(workdir, layout)
			if err := os.MkdirAll(markerDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(markerDir, ".blueprint"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := DefaultRegistry().Detect(workdir); codeOf(err) != "project_implementation_unknown" {
				t.Fatalf("base marker unexpectedly exposed as a project profile: %v", err)
			}
			runner := mustRunner(t, Options{
				WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
				ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
				ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
				},
			})
			detection, plan, err := runner.Plan("version", nil)
			if err != nil {
				t.Fatal(err)
			}
			if detection.ProfileID != "blueprint" || detection.Marker != filepath.ToSlash(filepath.Join(layout, ".blueprint")) || plan.Operation != "generate-version" {
				t.Fatalf("generate plan = detection %+v plan %+v", detection, plan)
			}
			result, err := runner.Run(context.Background(), "version", nil)
			if err != nil {
				t.Fatal(err)
			}
			markerPath := filepath.ToSlash(filepath.Join(layout, "_VERSION"))
			if result.Version != "v5.10.3" || result.TagCreated || len(result.GeneratedArtifacts) != 1 || result.GeneratedArtifacts[0] != markerPath {
				t.Fatalf("generate result = %+v", result)
			}
			if got := string(mustRead(t, filepath.Join(markerDir, "_VERSION"))); got != "v5.10.3\n" {
				t.Fatalf("generated marker = %q", got)
			}
		})
	}
}

func TestVersionGenerateSupportsPrivateSkillsMarkerWithoutCatalogEntry(t *testing.T) {
	catalog, err := repospkg.LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	for _, template := range catalog.Templates {
		if template.Marker == ".skills" {
			t.Fatalf("private skills marker leaked into public template catalog as %q", template.Name)
		}
	}
	for _, repository := range []string{"claude-code-skills", "skill-builder-templates"} {
		t.Run(repository, func(t *testing.T) {
			workdir := fixture(t, ".skills")
			marker := filepath.Join(workdir, ".cloudopsworks", "_VERSION")
			if err := os.WriteFile(marker, []byte("v5.10.2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := DefaultRegistry().Detect(workdir); codeOf(err) != "project_implementation_unknown" {
				t.Fatalf("skills marker unexpectedly exposed as a project profile: %v", err)
			}
			var calls []ToolCall
			runner := mustRunner(t, Options{
				WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
				ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
				ExecuteTool: func(_ context.Context, call ToolCall) (ToolExecution, error) {
					calls = append(calls, call)
					return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
				},
			})
			detection, plan, err := runner.Plan("version", nil)
			if err != nil {
				t.Fatal(err)
			}
			if detection.ProfileID != "skills" || detection.Marker != ".cloudopsworks/.skills" || plan.Operation != "generate-version" {
				t.Fatalf("generate plan = detection %+v plan %+v", detection, plan)
			}
			result, err := runner.Run(context.Background(), "version", nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.Version != "v5.10.3" || result.TagCreated || len(result.GeneratedArtifacts) != 1 || result.GeneratedArtifacts[0] != ".cloudopsworks/_VERSION" {
				t.Fatalf("generate result = %+v", result)
			}
			if got := string(mustRead(t, marker)); got != "v5.10.3\n" {
				t.Fatalf("generated marker = %q", got)
			}
			if len(calls) != 1 || calls[0].ToolName != "gitversion" || !contains(calls[0].Arguments, "MajorMinorPatch") || contains(calls[0].Arguments, "commit") || contains(calls[0].Arguments, "tag") || contains(calls[0].Arguments, "push") {
				t.Fatalf("generate calls = %+v", calls)
			}
		})
	}
}

func TestVersionGenerateSkillsMarkerDryRunAndConfirmation(t *testing.T) {
	workdir := fixture(t, ".skills")
	marker := filepath.Join(workdir, ".cloudopsworks", "_VERSION")
	if err := os.WriteFile(marker, []byte("v5.10.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mustRunner(t, Options{WorkDir: workdir, Generate: true}).Run(context.Background(), "version", nil); codeOf(err) != "project_confirmation_required" {
		t.Fatalf("generate without --yes error = %v, code = %q", err, codeOf(err))
	}

	runner := mustRunner(t, Options{
		WorkDir: workdir, Generate: true, DryRun: true, JSON: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
		ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
			return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
		},
	})
	result, err := runner.Run(context.Background(), "version", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Version != "v5.10.3" || result.TagCreated || result.FileChanges == nil || len(*result.FileChanges) != 1 || (*result.FileChanges)[0].Path != ".cloudopsworks/_VERSION" {
		t.Fatalf("generate preview = %+v", result)
	}
	if got := string(mustRead(t, marker)); got != "v5.10.2\n" {
		t.Fatalf("dry-run mutated marker: %q", got)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"tag_created":false`) || !strings.Contains(string(encoded), `"file_changes"`) || strings.Contains(string(encoded), `"generated_artifacts"`) {
		t.Fatalf("preview JSON = %s", encoded)
	}
}

func TestVersionGenerateSkillsMarkerChangesOnlyVersionFileInGitRepository(t *testing.T) {
	workdir := fixture(t, ".skills")
	marker := filepath.Join(workdir, ".cloudopsworks", "_VERSION")
	if err := os.WriteFile(marker, []byte("v5.10.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	initializeGitRepository(t, workdir)
	headBefore := gitOutput(t, workdir, "rev-parse", "HEAD")
	refsBefore := gitOutput(t, workdir, "show-ref")

	runner := mustRunner(t, Options{
		WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
		ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
		ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
			return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
		},
	})
	if _, err := runner.Run(context.Background(), "version", nil); err != nil {
		t.Fatal(err)
	}
	if got := gitOutput(t, workdir, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("HEAD changed: before %q after %q", headBefore, got)
	}
	if got := gitOutput(t, workdir, "show-ref"); got != refsBefore {
		t.Fatalf("refs changed: before %q after %q", refsBefore, got)
	}
	if got := gitOutput(t, workdir, "diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("index changed: %q", got)
	}
	if got := gitOutput(t, workdir, "diff", "--name-only"); got != ".cloudopsworks/_VERSION" {
		t.Fatalf("worktree changes = %q", got)
	}
}

func TestVersionGenerateSkillsMarkerRejectsUnsafeAndAmbiguousLayouts(t *testing.T) {
	t.Run("version file without eligibility marker", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(workdir, ".cloudopsworks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workdir, ".cloudopsworks", "_VERSION"), []byte("v5.10.2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_unsupported" {
			t.Fatalf("version-only layout error = %v, code = %q", err, codeOf(err))
		}
	})

	t.Run("github layout is not eligible", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(workdir, ".github"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workdir, ".github", ".skills"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_unsupported" {
			t.Fatalf("github skills marker error = %v, code = %q", err, codeOf(err))
		}
	})

	t.Run("marker symlink", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(workdir, ".cloudopsworks"), 0o755); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(workdir, "outside-marker")
		if err := os.WriteFile(outside, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(workdir, ".cloudopsworks", ".skills")); err != nil {
			t.Fatal(err)
		}
		if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_invalid" {
			t.Fatalf("symlink marker error = %v, code = %q", err, codeOf(err))
		}
	})

	t.Run("marker directory", func(t *testing.T) {
		workdir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(workdir, ".cloudopsworks", ".skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_invalid" {
			t.Fatalf("directory marker error = %v, code = %q", err, codeOf(err))
		}
	})

	t.Run("ambiguous marker", func(t *testing.T) {
		workdir := fixture(t, ".skills")
		if err := os.WriteFile(filepath.Join(workdir, ".cloudopsworks", ".golang"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_unsupported" {
			t.Fatalf("ambiguous marker error = %v, code = %q", err, codeOf(err))
		}
	})

	t.Run("layout symlink", func(t *testing.T) {
		workdir := t.TempDir()
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, ".skills"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "_VERSION"), []byte("outside\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(workdir, ".cloudopsworks")); err != nil {
			t.Fatal(err)
		}
		if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_invalid" {
			t.Fatalf("symlink layout error = %v, code = %q", err, codeOf(err))
		}
		if got := string(mustRead(t, filepath.Join(outside, "_VERSION"))); got != "outside\n" {
			t.Fatalf("outside target changed: %q", got)
		}
	})
}

func TestVersionGenerateBaseBlueprintMarkerRejectsAmbiguousLayout(t *testing.T) {
	workdir := fixture(t, ".blueprint")
	if err := os.WriteFile(filepath.Join(workdir, ".cloudopsworks", ".golang"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_unsupported" {
		t.Fatalf("ambiguous marker error = %v, code = %q", err, codeOf(err))
	}
}

func TestVersionGenerateChecksCatalogEligibilityBeforeConfirmation(t *testing.T) {
	ineligible := fixture(t, ".fluttermobile")
	if _, err := mustRunner(t, Options{WorkDir: ineligible, Generate: true}).Run(context.Background(), "version", nil); codeOf(err) != "project_version_marker_unsupported" {
		t.Fatalf("ineligible recognized marker error = %v, code = %q", err, codeOf(err))
	}

	eligible := fixture(t, ".iac")
	if _, err := mustRunner(t, Options{WorkDir: eligible, Generate: true}).Run(context.Background(), "version", nil); codeOf(err) != "project_confirmation_required" {
		t.Fatalf("eligible catalog marker confirmation error = %v, code = %q", err, codeOf(err))
	}
}

func TestLegacyBlueprintMarkerPathRequiresCatalogLayoutMarker(t *testing.T) {
	workdir := fixture(t, ".golang")
	if err := os.RemoveAll(filepath.Join(workdir, ".cloudopsworks")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workdir, ".cloudopsworks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyBlueprintMarkerPath(workdir); codeOf(err) != "project_version_marker_unsupported" {
		t.Fatalf("project marker alone was accepted: %v, code = %q", err, codeOf(err))
	}
}

func TestLegacyBlueprintMarkerPathSupportsLegacyLayoutAndRejectsUnsafeOrAmbiguousLayouts(t *testing.T) {
	legacy := fixture(t, ".golang")
	if err := os.RemoveAll(filepath.Join(legacy, ".cloudopsworks")); err != nil {
		t.Fatal(err)
	}
	legacyRoot := filepath.Join(legacy, ".github")
	if err := os.MkdirAll(legacyRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyRoot, ".golang"), []byte("managed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := legacyBlueprintMarkerPath(legacy); err != nil || got != ".github/_VERSION" {
		t.Fatalf("legacy marker path = %q, %v", got, err)
	}

	unsafe := fixture(t, ".golang")
	marker := filepath.Join(unsafe, ".cloudopsworks", ".golang")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(unsafe, ".golang"), marker); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyBlueprintMarkerPath(unsafe); codeOf(err) != "project_version_marker_invalid" {
		t.Fatalf("symlink template marker error = %v, code = %q", err, codeOf(err))
	}
	unsafeVersion := fixture(t, ".golang")
	versionPath := filepath.Join(unsafeVersion, ".cloudopsworks", "_VERSION")
	if err := os.Symlink(filepath.Join(unsafeVersion, "outside-version"), versionPath); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyBlueprintMarkerPath(unsafeVersion); codeOf(err) != "project_version_marker_invalid" {
		t.Fatalf("symlink marker target error = %v, code = %q", err, codeOf(err))
	}

	ambiguous := fixture(t, ".golang")
	legacyRoot = filepath.Join(ambiguous, ".github")
	if err := os.MkdirAll(legacyRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyRoot, ".golang"), []byte("managed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyBlueprintMarkerPath(ambiguous); codeOf(err) != "project_version_marker_unsupported" {
		t.Fatalf("multiple layouts error = %v, code = %q", err, codeOf(err))
	}
}

type failingProjectAtomicTempFile struct {
	*os.File
	chmodErr error
	writeErr error
}

func (f failingProjectAtomicTempFile) Chmod(mode os.FileMode) error {
	if f.chmodErr != nil {
		return f.chmodErr
	}
	return f.File.Chmod(mode)
}

func (f failingProjectAtomicTempFile) Write(data []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(data)
}

type failingProjectRootAtomicTempFile struct {
	*os.File
	chmodErr error
	writeErr error
	closeErr error
	closed   *bool
}

func (f failingProjectRootAtomicTempFile) Chmod(mode os.FileMode) error {
	if f.chmodErr != nil {
		return f.chmodErr
	}
	return f.File.Chmod(mode)
}

func (f failingProjectRootAtomicTempFile) Write(data []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(data)
}

func (f failingProjectRootAtomicTempFile) Close() error {
	err := f.File.Close()
	*f.closed = true
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

func TestVersionGenerateRootedMarkerWriteFailuresPreserveDestinationAndCleanTemporary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		chmodErr error
		writeErr error
		closeErr error
		replace  bool
	}{
		{name: "chmod", chmodErr: errors.New("chmod failed")},
		{name: "write", writeErr: errors.New("write failed")},
		{name: "close", closeErr: errors.New("close failed")},
		{name: "replace", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := fixture(t, ".golang")
			layout := filepath.Join(workdir, ".cloudopsworks")
			marker := filepath.Join(layout, "_VERSION")
			if err := os.WriteFile(marker, []byte("original\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			originalCreate := createProjectRootAtomicTempFile
			var closed bool
			createProjectRootAtomicTempFile = func(root *os.Root) (string, projectAtomicTempFile, error) {
				name, file, err := newProjectRootAtomicTempFile(root)
				if err != nil {
					return "", nil, err
				}
				return name, failingProjectRootAtomicTempFile{
					File: file, chmodErr: tc.chmodErr, writeErr: tc.writeErr, closeErr: tc.closeErr, closed: &closed,
				}, nil
			}
			t.Cleanup(func() { createProjectRootAtomicTempFile = originalCreate })

			originalReplace := replaceProjectMarkerAtomicFileInRoot
			if tc.replace {
				replaceProjectMarkerAtomicFileInRoot = func(*os.Root, string, string) error {
					return errors.New("replace failed")
				}
			}
			t.Cleanup(func() { replaceProjectMarkerAtomicFileInRoot = originalReplace })

			runner := mustRunner(t, Options{
				WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
				ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
				ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
				},
			})
			if _, err := runner.Run(context.Background(), "version", nil); codeOf(err) != "project_operation_failed" {
				t.Fatalf("Run(version --generate) error = %v, code = %q", err, codeOf(err))
			}
			if !closed {
				t.Fatal("temporary marker handle was not closed")
			}
			if got := string(mustRead(t, marker)); got != "original\n" {
				t.Fatalf("destination changed after temporary failure: %q", got)
			}
			if temporary, err := filepath.Glob(filepath.Join(layout, ".tronador-marker-*")); err != nil || len(temporary) != 0 {
				t.Fatalf("temporary marker files = %v, %v", temporary, err)
			}
		})
	}
}

func TestWriteProjectFileAtomicallyPreservesDestinationOnTemporaryFailure(t *testing.T) {
	for _, test := range []struct {
		name     string
		chmodErr error
		writeErr error
	}{
		{name: "chmod", chmodErr: errors.New("chmod failed")},
		{name: "write", writeErr: errors.New("write failed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "_VERSION")
			if err := os.WriteFile(target, []byte("original\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			oldFactory := createProjectAtomicTempFile
			createProjectAtomicTempFile = func(dir, pattern string) (projectAtomicTempFile, error) {
				file, err := os.CreateTemp(dir, pattern)
				if err != nil {
					return nil, err
				}
				return failingProjectAtomicTempFile{File: file, chmodErr: test.chmodErr, writeErr: test.writeErr}, nil
			}
			t.Cleanup(func() { createProjectAtomicTempFile = oldFactory })

			if err := writeProjectFileAtomically(target, []byte("replacement\n"), 0o644); err == nil {
				t.Fatal("writeProjectFileAtomically unexpectedly succeeded")
			}
			if got := string(mustRead(t, target)); got != "original\n" {
				t.Fatalf("destination replaced after temporary failure: %q", got)
			}
			if temporary, err := filepath.Glob(filepath.Join(dir, ".tronador-version-*")); err != nil || len(temporary) != 0 {
				t.Fatalf("temporary files = %v, %v", temporary, err)
			}
		})
	}
}

func TestWriteProjectFileAtomicallyCleansTemporaryOnReplacementFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "_VERSION")
	if err := os.WriteFile(target, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	originalReplace := replaceProjectAtomicFile
	replaceProjectAtomicFile = func(string, string) error { return errors.New("replace failed") }
	t.Cleanup(func() { replaceProjectAtomicFile = originalReplace })

	if err := writeProjectFileAtomically(target, []byte("replacement\n"), 0o644); err == nil {
		t.Fatal("writeProjectFileAtomically unexpectedly succeeded")
	}
	if got := string(mustRead(t, target)); got != "original\n" {
		t.Fatalf("destination replaced after replacement failure: %q", got)
	}
	if temporary, err := filepath.Glob(filepath.Join(dir, ".tronador-version-*")); err != nil || len(temporary) != 0 {
		t.Fatalf("temporary files = %v, %v", temporary, err)
	}
}

func TestVersionGenerateFailsClosedWhenCatalogLayoutIsSwapped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		layout string
	}{
		{name: "cloudopsworks", layout: ".cloudopsworks"},
		{name: "github", layout: ".github"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workdir := fixture(t, ".golang")
			if tc.layout == ".github" {
				if err := os.RemoveAll(filepath.Join(workdir, ".cloudopsworks")); err != nil {
					t.Fatal(err)
				}
			}
			layout := filepath.Join(workdir, tc.layout)
			if err := os.MkdirAll(layout, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(layout, ".golang"), []byte("managed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(layout, "_VERSION"), []byte("v5.10.2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			external := t.TempDir()
			if err := os.WriteFile(filepath.Join(external, "_VERSION"), []byte("outside\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			pinned := filepath.Join(workdir, "pinned-"+strings.TrimPrefix(tc.layout, "."))
			oldHook := beforeProjectMarkerAtomicTempCreate
			beforeProjectMarkerAtomicTempCreate = func() {
				if err := os.Rename(layout, pinned); err != nil {
					t.Fatalf("pin layout: %v", err)
				}
				if err := os.Symlink(external, layout); err != nil {
					t.Fatalf("swap layout for symlink: %v", err)
				}
			}
			t.Cleanup(func() { beforeProjectMarkerAtomicTempCreate = oldHook })

			runner := mustRunner(t, Options{
				WorkDir: workdir, Generate: true, Yes: true, NoInstallTools: true,
				ToolPaths: map[string]string{"gitversion": executable(t, "gitversion")},
				ExecuteTool: func(context.Context, ToolCall) (ToolExecution, error) {
					return ToolExecution{Stdout: `{"MajorMinorPatch":"5.10.3"}`}, nil
				},
			})
			if _, err := runner.Run(context.Background(), "version", nil); codeOf(err) != "project_operation_failed" {
				t.Fatalf("Run(version --generate) error = %v, code = %q", err, codeOf(err))
			}
			if got := string(mustRead(t, filepath.Join(external, "_VERSION"))); got != "outside\n" {
				t.Fatalf("external marker was overwritten: %q", got)
			}
			if got := string(mustRead(t, filepath.Join(pinned, "_VERSION"))); got != "v5.10.2\n" {
				t.Fatalf("pinned marker changed despite failed closed generation: %q", got)
			}
			if temporary, err := filepath.Glob(filepath.Join(pinned, ".tronador-marker-*")); err != nil || len(temporary) != 0 {
				t.Fatalf("temporary marker files = %v, %v", temporary, err)
			}
		})
	}
}

func TestSecureProjectMarkerRootSupport(t *testing.T) {
	for _, tc := range []struct {
		goos string
		want bool
	}{
		{goos: "darwin", want: true},
		{goos: "windows", want: true},
		{goos: "js", want: false},
		{goos: "plan9", want: false},
	} {
		if got := secureProjectMarkerRootSupported(tc.goos); got != tc.want {
			t.Errorf("secureProjectMarkerRootSupported(%q) = %v, want %v", tc.goos, got, tc.want)
		}
	}
}

func TestLegacyBlueprintMarkerTargetClosesRetainedLayoutOnLaterLayoutError(t *testing.T) {
	workdir := fixture(t, ".golang")
	if err := os.WriteFile(filepath.Join(workdir, ".github"), []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldClose := closeProjectMarkerRoot
	var closed int
	closeProjectMarkerRoot = func(root *os.Root) error {
		closed++
		return oldClose(root)
	}
	t.Cleanup(func() { closeProjectMarkerRoot = oldClose })
	if _, err := legacyBlueprintMarkerTarget(workdir); codeOf(err) != "project_version_marker_invalid" {
		t.Fatalf("legacyBlueprintMarkerTarget error = %v, code = %q", err, codeOf(err))
	}
	if closed != 1 {
		t.Fatalf("retained candidate roots closed = %d, want 1", closed)
	}
}
