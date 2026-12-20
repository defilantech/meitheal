# Language-agnostic execution and gates (v0.2+)

Starting in **v0.2.0**, Meitheal is language-agnostic by default. When
`gateProfile` is omitted or leaves `language` unset, Meitheal resolves to the
`generic` profile and enforces only universal git invariants (`ownedFiles`
scope with optional `companionPaths`, secret/merge-conflict hygiene, any
repo-defined `checkCommand`/`commands`, and execution budgets).

Repositories that want the legacy Foreman Go/LLMKube static-analysis and
grounding rail suite (`RunCoderGate`, `claim-evidence`, `workClassPolicy`, and
the LLMKube `make` gate targets) can opt in explicitly:

```yaml
spec:
  gateProfile:
    legacyForemanChecks: true
```

For arbitrary-language repositories (Go, Rust, Python, TypeScript, Terraform),
configure three optional v0.2 fields on your `RepositoryBoard` (propagated to
every `Workload` and `AgenticTask`):

- **`spec.workspace`**: bring your own dev container image (`image`,
  `imagePullSecrets`), a persistent multi-language dependency cache PVC
  (`cachePVCName`, `cacheMountPath`), extra `env`, and an optional
  `setupCommand`. Meitheal injects `meitheal-agent` (and `opencode` if present)
  into `/meitheal-bin` via an `initContainer`.
- **`spec.defaults.runtime`**: select the inner coding harness per board
  (`native` or `opencode-serve`), backed by LLMKube and live `TurnStream`.
- **`spec.defaults.waitForCI`**: open a Draft PR on completion, poll the
  repository's real GitHub Actions / commit status checks, automatically
  dispatch coder fix rounds (`cifix-1..N`, bounded by `maxCIIterations`) with
  the failing CI job logs, and mark the PR Ready for Review once CI is green.

This page covers the `gateProfile` field, built-in language presets, toolchain
availability inside dev/gate images, and a verified end-to-end example.

## The gate, briefly

When a coder branch is ready, Meitheal runs it through a verify gate before a
reviewer ever sees it. The gate is a short-lived Kubernetes Job: it clones the
branch into a clean workspace, runs format, lint, build, and test commands in
order, checks the tree is clean afterward, and emits `GATE PASS` or
`GATE FAIL`. A failing gate stops the pipeline. Nothing about that shape is
Go-specific except the commands it runs, and those are what `gateProfile`
configures.

## The `gateProfile` field

`gateProfile` lives on `AgenticTask.spec` (and is honored by both the in-loop
fast gate and the clean-room verify Job):

```yaml
spec:
  gateProfile:
    language: python          # selects a built-in preset
    image: python:3.13        # container image the gate Job runs in
    sourceExtensions: [".py"] # extensions the scope guard treats as source
    testLayout:               # where tests live, when not beside the code
      testRoot: tests
      sourceRoot: src
    commands:                 # overrides; empty fields keep the preset value
      format: "ruff format --check ."
      lint: "ruff check ."
      build: "python -m compileall ."
      test: "pytest -q"
```

Every field is optional. The resolver merges your profile over the selected
language preset, so you only specify what differs. An omitted or empty
`gateProfile` resolves to the Go preset, byte-for-byte identical to the gate
that shipped before this field existed.

### Setting it from a Workload

You rarely author `AgenticTask`s by hand — a `Workload` decomposes into them.
`Workload.spec.gateProfile` is the workload-wide default: the reconciler copies
it onto every task it renders (issue-batch, explicit pipeline, and escalation
steps alike), so a Workload-driven source (a work-queue bridge) can gate a
non-Go repo without hand-authoring tasks.

```yaml
apiVersion: meitheal.dev/v1alpha1
kind: Workload
spec:
  repo: your-org/your-node-app
  issues: [42]
  coderAgentRef: { name: coder }
  verifierAgentRef: { name: gate }
  gateProfile:
    language: node          # every decomposed task inherits this
```

For a mixed-language pipeline, `pipeline[].gateProfile` overrides the
workload-level default for that step only. Resolution is step → workload →
Go preset.

### Declaring where tests live (`testLayout`)

The reviewer's scope-overlap check verifies that a diff touches the files an
issue names. For "add tests for X" issues, a test file counts as touching the
module it covers, but only when the check can fold the test file's path back
to that module. Out of the box it folds the beside-the-code conventions:
`x.test.ts` and `x.spec.ts` beside `x.ts`, `x_test.go` beside `x.go`,
`test_x.py` and `x_test.py` beside `x.py`.

That folding preserves the directory, so it cannot express a **parallel test
tree**, where the directory differs too. `testLayout` declares the
convention:

```yaml
gateProfile:
  language: generic
  sourceExtensions: [".java"]
  testLayout:
    testRoot: src/test/java     # where the tests live
    sourceRoot: src/main/java   # where the code they cover lives
```

With a layout declared, a path under `testRoot` is folded by rewriting the
root and stripping the test decoration from the basename, including the
suffix forms the beside-the-code rules do not know:

| repository style | test file | folds to |
|---|---|---|
| Maven / Gradle | `src/test/java/a/FooTest.java` | `src/main/java/a/Foo.java` |
| Ruby RSpec | `spec/relnotes_spec.rb` (`testRoot: spec`, `sourceRoot: scripts`) | `scripts/relnotes.rb` |
| pytest tree | `tests/test_relnotes.py` (`testRoot: tests`, `sourceRoot: scripts`) | `scripts/relnotes.py` |
| C# / NUnit | `tests/FooTests.cs` (`testRoot: tests`, `sourceRoot: src`) | `src/Foo.cs` |

Without the declaration, each of those diffs reads as touching none of the
files the issue names: a correct "add tests for X" branch is demoted for
scope drift and the task burns its attempt budget with no PR
([#1447](https://github.com/defilantech/LLMKube/issues/1447)). Both fields
are optional; an unset `testLayout` keeps the beside-the-code behaviour
exactly, and a path outside `testRoot` falls back to it.

Two boundaries worth knowing. Declaring a layout changes nothing until the
profile carrying it reaches the task, so a bridge that maintains its own
gate-profile map must add the field per repository. And the folding is
name-based: a test file named after a **feature** rather than its module
(`tests/test_dedup.py` covering `app.py`) cannot be expressed by any layout;
that class is tracked in
[#1610](https://github.com/defilantech/LLMKube/issues/1610).

### Built-in presets

`language` selects one of these presets. Each sets a default image, the source
extensions, and the four (or five) commands.

| Language  | Image         | Format               | Lint                  | Build                   | Test         |
|-----------|---------------|----------------------|-----------------------|-------------------------|--------------|
| `go`      | `golang:1.26` | `gofmt -l .`         | `golangci-lint run ./...` | `go build ./...`    | `go test ./...` |
| `python`  | `python:3.13` | `ruff format --check .` | `ruff check .`     | `python -m compileall .`| `pytest -q`  |
| `rust`    | `rust:1`      | `cargo fmt --check`  | `cargo clippy`        | `cargo build`           | `cargo test` |
| `node`    | `node:22`     | `prettier --check .` | `eslint .`            | (none)                  | `npm test`   |
| `generic` | (none)        | (none)               | (none)                | (none)                  | (none)       |

The `go` preset also runs a codegen check (`make manifests && make
chart-crds`) and the bite check (it confirms new tests fail against pre-change
production code). Both are Go-specific and do not run on the other presets.
Use `generic` when no preset fits: it sets nothing, so every command you want
must be set explicitly under `commands`.

Empty commands are skipped, not run as no-ops. A `node` profile, for example,
runs format, lint, and test but no build step.

## The one gotcha: tools must exist in the image

The gate Job runs your commands inside `gateProfile.image`. The preset images
are the official base images, and those are deliberately minimal: `python:3.13`
ships Python but **not** ruff or pytest; `node:22` ships Node but not prettier
or eslint. If the gate calls a tool the image does not have, the gate fails on
"command not found", not on your code.

Two ways to make the tools present:

### Option 1: install in the command (zero infrastructure)

Prepend the install to each command. Works against any stock image, costs a few
seconds per run while the package manager resolves cached wheels:

```yaml
gateProfile:
  language: python
  image: python:3.13
  commands:
    format: "pip install -q ruff && ruff format --check ."
    lint:   "pip install -q ruff && ruff check ."
    build:  "python -m compileall ."
    test:   "pip install -q pytest && pytest -q"
```

This is the right default for getting started and for the example repo below.

### Option 2: a pre-baked image (faster, you own it)

Publish an image that already has your tools (and your project's dependencies)
and point `gateProfile.image` at it. The gate runs the commands directly:

```yaml
gateProfile:
  language: python
  image: ghcr.io/your-org/your-project-ci:latest   # has ruff + pytest + deps
  commands:
    test: "pytest -q"
```

This is the right choice once the project has real dependencies, because
installing them in-command on every gate run gets slow.

If the image is in a private registry, the gate pod needs a pull secret. The
gate Job runs as the namespace's `default` ServiceAccount, so give the agent the
Secret names with `--gate-image-pull-secrets=name1,name2`. The chart does this
for you: install it with

```yaml
imagePullSecrets:
  - name: registry-cred
```

and every agent pool passes `registry-cred` to its gate Jobs. The Secret must
exist in the namespace the gate Jobs run in (the agent's `--meitheal-namespace`,
the release namespace by default).

## A verified example

The [`defilantech/meitheal-python-example`](https://github.com/defilantech/meitheal-python-example)
repo is a minimal Python project wired for exactly this. It ships a
`celsius_to_fahrenheit` function, a seeded task to add its
`fahrenheit_to_celsius` companion, and an `AgenticTask` with the Python
`gateProfile` using the install-in-command approach so it runs against stock
`python:3.13` with no image to build.

Running the gate against a clean branch produces:

```
=== clone defilantech/meitheal-python-example @ gate-pass-demo ===
=== pip install -q ruff && ruff format --check . ===
2 files already formatted
=== pip install -q ruff && ruff check . ===
All checks passed!
=== python -m compileall src tests ===
Compiling 'src/temperature.py'...
Compiling 'tests/test_temperature.py'...
=== pip install -q pytest && pytest -q ===
.....                                                                    [100%]
5 passed in 0.01s
GATE PASS
```

And against a branch with a real bug (a `fahrenheit_to_celsius` that forgets to
subtract 32), the same gate catches it:

```
=== pip install -q pytest && pytest -q ===
...FF                                                                    [100%]
    def test_fahrenheit_freezing():
>       assert fahrenheit_to_celsius(32.0) == 0.0
E       assert 17.77777777777778 == 0.0
2 failed, 3 passed in 0.01s
GATE FAIL
```

Same harness, same gate Job, Python commands. The gate passes correct code and
fails buggy code, which is the whole point.

## See also

- [`defilantech/meitheal-python-example`](https://github.com/defilantech/meitheal-python-example): clone-and-run sample project for this page.
- [Meitheal overview](/docs/meitheal): the CRDs and the coder / verifier / reviewer pipeline.
- [M4 verifier runbook](./runbook-m4): standing up the verify gate on a node.
