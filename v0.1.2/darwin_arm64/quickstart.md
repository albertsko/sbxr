Run: 47305507823
Tag: v0.1.2
Commit: 08c6495c7645d4d86772f202194e3f0fdfbae4c4
record.json SHA-256: 7a06215be7cf6a7a42105640c576327125f0de974e196b1b259e0cdb13151003
Darwin archive SHA-256: 7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536
+ timeout 25m mise run test:quickstart prepare
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v012/tasks/test-quickstart prepare
/Users/albertsko/.cache/sbxr/e2e/images/linux-arm64
+ timeout 35m mise run test:quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz 7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v012/tasks/test-quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz 7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536
Quickstart: Darwin/arm64 archive=sbxr_0.1.2_darwin_arm64.tar.gz sha256=7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536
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
--- PASS: TestQuickstart (33.24s)
PASS
ok  	command-line-arguments	33.603s
+ echo 'quickstart exit=0'
quickstart exit=0
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/docker-qs.5RXYNJ

Verdict: PASS. Prepare and archive test exited 0 (TestQuickstart 33.24 s). Default launchd service confirmed absent after tests (lookup 113).
