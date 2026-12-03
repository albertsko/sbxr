Run: 47211398197
Tag: v0.1.1
Commit: a56abc7aab5640416ee26abde75d782dbc2eb4e8
record.json SHA-256: f5df737205297f2d0d42074ea08c2340454f18912f713b8fcb05d7116400d3c3
Darwin archive SHA-256: f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6
+ timeout 25m mise run test:quickstart prepare
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v011/tasks/test-quickstart prepare
/Users/albertsko/.cache/sbxr/e2e/images/linux-arm64
+ timeout 35m mise run test:quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v011/tasks/test-quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6
Quickstart: Darwin/arm64 archive=sbxr_0.1.1_darwin_arm64.tar.gz sha256=f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6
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
--- PASS: TestQuickstart (37.07s)
PASS
ok  	command-line-arguments	37.313s
+ echo 'quickstart exit=0'
quickstart exit=0
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/docker-qs.Qg83Ol

Verdict: PASS. Prepare and archive test exited 0 (TestQuickstart 37.07 s). Default launchd service confirmed absent after tests (lookup 113).
