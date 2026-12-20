# Changelog

## [0.2.4](https://github.com/defilantech/meitheal/compare/v0.2.3...v0.2.4) (2026-12-20)


### Features

* **controller:** add planned-slice review-fix iterations and PR/QA polish ([#97](https://github.com/defilantech/meitheal/issues/97)) ([d7e9404](https://github.com/defilantech/meitheal/commit/d7e9404d6adf0835aa67449d9d6303a201d16c04))

## [0.2.3](https://github.com/defilantech/meitheal/compare/v0.2.2...v0.2.3) (2026-12-20)


### Bug Fixes

* **agent:** validate RawSummary and extra.slicePlan in planner YAML verifier ([#95](https://github.com/defilantech/meitheal/issues/95)) ([ba934a0](https://github.com/defilantech/meitheal/commit/ba934a082059c5c41a8316afd2f5a9d6702e84ea))

## [0.2.2](https://github.com/defilantech/meitheal/compare/v0.2.1...v0.2.2) (2026-12-20)


### Features

* **pr:** inject repo PR templates into coder prompts and enrich CI-watch PRs ([#93](https://github.com/defilantech/meitheal/issues/93)) ([c49dcf2](https://github.com/defilantech/meitheal/commit/c49dcf2bb6ef8f355ee6c8a8e73213c6c66157db))

## [0.2.1](https://github.com/defilantech/meitheal/compare/v0.2.0...v0.2.1) (2026-12-20)


### Bug Fixes

* **agent,board:** gate legacy reviewer rails, fix read-only stuck-loop, validate planner YAML in-loop & fix cd/pill bugs ([#90](https://github.com/defilantech/meitheal/issues/90)) ([903a89c](https://github.com/defilantech/meitheal/commit/903a89c14740d7dc62cd2a511e3cc83e728ca370))

## [0.2.0](https://github.com/defilantech/meitheal/compare/v0.1.6...v0.2.0) (2026-12-20)


### ⚠ BREAKING CHANGES

* switch default GateProfile to language-agnostic generic mode for v0.2.0 ([#89](https://github.com/defilantech/meitheal/issues/89))

### Features

* **board:** preserve scroll on SSE refresh & add OpenCode-style live Stream view ([#86](https://github.com/defilantech/meitheal/issues/86)) ([51bd1e0](https://github.com/defilantech/meitheal/commit/51bd1e0909b9bf078bb6a6042d56b2fe3f4dda0a))
* switch default GateProfile to language-agnostic generic mode for v0.2.0 ([#89](https://github.com/defilantech/meitheal/issues/89)) ([ea84600](https://github.com/defilantech/meitheal/commit/ea84600a0bdaba1cc835e697eab5be8f786e917c))
* v0.2 language-agnostic execution, repo dev images, pluggable OpenCode runner & real-CI loop ([#87](https://github.com/defilantech/meitheal/issues/87)) ([e7a0d87](https://github.com/defilantech/meitheal/commit/e7a0d87d9e1712dded03b01d9cd5a5d1284f99c9))

## [0.1.6](https://github.com/defilantech/meitheal/compare/v0.1.5...v0.1.6) (2026-12-19)


### Features

* **agent:** enforce ownedFiles scope, protect PR branches from WIP pushes, and add chart parity ([#84](https://github.com/defilantech/meitheal/issues/84)) ([fc4a373](https://github.com/defilantech/meitheal/commit/fc4a373f888010ee62219ce140b6002f3584a250))

## [0.1.5](https://github.com/defilantech/meitheal/compare/v0.1.4...v0.1.5) (2026-12-19)


### Bug Fixes

* **deps:** bump Go to 1.27.5 and golang.org/x/net to v0.64.0 ([#82](https://github.com/defilantech/meitheal/issues/82)) ([28e7d78](https://github.com/defilantech/meitheal/commit/28e7d78ec7c1d94eb143d86b544f50b364ab8de7))

## [0.1.4](https://github.com/defilantech/meitheal/compare/v0.1.3...v0.1.4) (2026-12-19)


### Features

* autonomous org Initiative controller, hardened sandboxing, and read-only live agent stream ([#80](https://github.com/defilantech/meitheal/issues/80)) ([1b10cda](https://github.com/defilantech/meitheal/commit/1b10cda0f9c86727dfcadbce9d94b0ab73c2e25d))


### Bug Fixes

* **chart:** guard nil .Values.board and .Values.sandbox on helm upgrade --reuse-values ([#77](https://github.com/defilantech/meitheal/issues/77)) ([5f22a1f](https://github.com/defilantech/meitheal/commit/5f22a1f5074f2750f36752f2f44ecdf5efcbfda8))

## [0.1.3](https://github.com/defilantech/meitheal/compare/v0.1.2...v0.1.3) (2026-12-09)


### Features

* **agent:** add direct opencode serve driver with Decision form relay ([#71](https://github.com/defilantech/meitheal/issues/71)) ([4224ea8](https://github.com/defilantech/meitheal/commit/4224ea8650f3d3ae3e3b6056ce472c0a8867f65e))
* **api:** add Decision CRD, validating webhook, and cluster CLI ([#66](https://github.com/defilantech/meitheal/issues/66)) ([6f19fa1](https://github.com/defilantech/meitheal/commit/6f19fa1ff5babfcc903d2e7378c11bbd550f3bcd))
* **api:** add RepositoryBoard CRD and ETag GitHub issue/PR sync controller ([#73](https://github.com/defilantech/meitheal/issues/73)) ([2a63ca1](https://github.com/defilantech/meitheal/commit/2a63ca17807f7904fba1685b631ae5094b540c20))
* **board:** add cmd/meitheal-board API server, K8s Informers, and SSE stream ([#74](https://github.com/defilantech/meitheal/issues/74)) ([acab57c](https://github.com/defilantech/meitheal/commit/acab57c54d6c48800414224dbb7fbfdc7a4f66c4))
* **board:** add Docker/GoReleaser packaging, Workload cancel reconciliation, and lab manifests ([#76](https://github.com/defilantech/meitheal/issues/76)) ([0721c15](https://github.com/defilantech/meitheal/commit/0721c152274b5a134318881d8fa6a5fed6891a13))
* **board:** embed Kanban SPA, Fleet Strip, and Decision inbox into meitheal-board ([#75](https://github.com/defilantech/meitheal/issues/75)) ([cb27631](https://github.com/defilantech/meitheal/commit/cb276317ef94315e359fc2e1811abcb61a36491b))
* **planner:** add in-cluster plan task and Workload approval lifecycle ([#68](https://github.com/defilantech/meitheal/issues/68)) ([4985160](https://github.com/defilantech/meitheal/commit/4985160c5bca8c4031a548962ca69ee635f3a3f2))
* **scheduler:** serialize concurrent tasks with overlapping ownedFiles ([#69](https://github.com/defilantech/meitheal/issues/69)) ([86fabf7](https://github.com/defilantech/meitheal/commit/86fabf7bd85f52f987d023ce65ffe2a33cf45320))


### Bug Fixes

* **agent:** fence pushes and PRs on claim ownership and add structured plan PR body ([#72](https://github.com/defilantech/meitheal/issues/72)) ([2e8ecb5](https://github.com/defilantech/meitheal/commit/2e8ecb52366cdb38501270d9ccd0c69f205a1a9d))


### Documentation

* add Command Center Phase 1 and 2 architecture proposal ([#65](https://github.com/defilantech/meitheal/issues/65)) ([9563be3](https://github.com/defilantech/meitheal/commit/9563be38e4b46bec6ccc8c57b0d5f8d762263020))

## [0.1.2](https://github.com/defilantech/meitheal/compare/v0.1.1...v0.1.2) (2026-11-27)


### Features

* give the intent planner the contents of the files most related to the issue ([#52](https://github.com/defilantech/meitheal/issues/52)) ([873d483](https://github.com/defilantech/meitheal/commit/873d4830eb7b2baa27dab30a8d38d6c20271dd1c))
* lint planned intents against the repository before queueing them ([#50](https://github.com/defilantech/meitheal/issues/50)) ([92d6d58](https://github.com/defilantech/meitheal/commit/92d6d5884fc42263333e685807196373e07f3d5f))


### Bug Fixes

* derive a failed run's park reason from its tasks' verdicts ([#49](https://github.com/defilantech/meitheal/issues/49)) ([a95dbe6](https://github.com/defilantech/meitheal/commit/a95dbe607fd3d8924cd0b434d7053c3b1f919916))
* pull gate Job images with the chart's imagePullSecrets ([#48](https://github.com/defilantech/meitheal/issues/48)) ([4b03ba7](https://github.com/defilantech/meitheal/commit/4b03ba7352a93bee3d14f403e98c9825891780ed))
* re-review an untrusted reviewer NO-GO instead of opening a fix iteration ([#51](https://github.com/defilantech/meitheal/issues/51)) ([01f5c9f](https://github.com/defilantech/meitheal/commit/01f5c9fa7450e8e8357820d38f8c160f9a403b89))
* scope the planner's test rule to behaviour changes and state rule precedence ([#47](https://github.com/defilantech/meitheal/issues/47)) ([a35a458](https://github.com/defilantech/meitheal/commit/a35a458ab908e24f1c263b34bc095c3e7352561a))

## [0.1.1](https://github.com/defilantech/meitheal/compare/v0.1.0...v0.1.1) (2026-11-27)


### Bug Fixes

* build the meitheal cli for windows again ([#39](https://github.com/defilantech/meitheal/issues/39)) ([f779ff4](https://github.com/defilantech/meitheal/commit/f779ff4099f9615fbfe7069bb8f9534d04eae512))

## [0.1.0](https://github.com/defilantech/meitheal/compare/v0.1.0...v0.1.0) (2026-11-27)


### ⚠ BREAKING CHANGES

* the new API group means new CRDs. Meitheal installs beside an existing Foreman release instead of upgrading it; the README's migration section covers moving an existing install.

### Features

* meitheal run drives a queue unattended, with a planner and a GPU gate ([#38](https://github.com/defilantech/meitheal/issues/38)) ([d6520da](https://github.com/defilantech/meitheal/commit/d6520da9486b3ea47e93b93e0ca76756deb138bb))
* rename Foreman to Meitheal ([48d3140](https://github.com/defilantech/meitheal/commit/48d3140d050b48f59dda478d1b6e98e7f019847f))


### Documentation

* add a Celtic knot logo, light and dark lockups and a social preview ([#36](https://github.com/defilantech/meitheal/issues/36)) ([cda5c6e](https://github.com/defilantech/meitheal/commit/cda5c6e3e76dacff151d1952c73821f2b15e0cbc))
* add a migration guide for Foreman users ([#3](https://github.com/defilantech/meitheal/issues/3)) ([d9fb579](https://github.com/defilantech/meitheal/commit/d9fb579dc6808462a6e512a63cad36b2fa9cc231))
