Run: 47340094158
Tag: v0.1.3
Commit: 7014dd34e6aaf76479aee4dfe5d339db63d07526
record.json SHA-256: 28b4b3e282ee2038e74b899c44bfb256c73453e6883b8c38267689baf21b7bd5
Darwin archive SHA-256: e6bf0c87ba70ad26effe28a910eaa6a8873b24776f1ff9b90ea49b617d31cd58
+ timeout 25m mise run test:quickstart prepare
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v013/tasks/test-quickstart prepare
/Users/albertsko/.cache/sbxr/e2e/images/linux-arm64
+ timeout 35m mise run test:quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/960c0531-dc5f-4073-926d-9fd22ecc8022/scratchpad/v013/archive.PIiEGP/sbxr_0.1.3_darwin_arm64.tar.gz e6bf0c87ba70ad26effe28a910eaa6a8873b24776f1ff9b90ea49b617d31cd58
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v013/tasks/test-quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/960c0531-dc5f-4073-926d-9fd22ecc8022/scratchpad/v013/archive.PIiEGP/sbxr_0.1.3_darwin_arm64.tar.gz e6bf0c87ba70ad26effe28a910eaa6a8873b24776f1ff9b90ea49b617d31cd58
Quickstart: Darwin/arm64 archive=sbxr_0.1.3_darwin_arm64.tar.gz sha256=e6bf0c87ba70ad26effe28a910eaa6a8873b24776f1ff9b90ea49b617d31cd58
=== RUN   TestQuickstart
quickstart: init
quickstart: doctor
quickstart: create
quickstart: context
quickstart: environment
quickstart: inspect
quickstart: nginx
quickstart: loopback
quickstart: deny
quickstart: denied
quickstart: preview
quickstart: allow
quickstart: retry
quickstart: credential
quickstart: remove
--- PASS: TestQuickstart (36.28s)
PASS
ok  	command-line-arguments	36.540s
+ echo 'quickstart exit=0'
quickstart exit=0
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/960c0531-dc5f-4073-926d-9fd22ecc8022/scratchpad/v013/docker-qs.mgHYcI

Verdict: PASS. Prepare and archive test exited 0 (TestQuickstart 36.28 s). Default launchd service confirmed absent after tests (lookup 113).
