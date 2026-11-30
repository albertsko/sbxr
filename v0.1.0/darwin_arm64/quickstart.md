Run: 46528851630
Tag: v0.1.0
Commit: c1bbe81fe4ed0cf10758733e0c73b6ff5d188b8c
record.json SHA-256: d1f699b966cdce372afd7635d2ee7e2dbd66ec4bba9b74a729824731e9270621
Darwin archive SHA-256: 149bbe3d03791c461eda71418d28954df2161f9e1fe35276effca4f6fa72958f

+ timeout 25m mise run test:quickstart prepare
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v010/tasks/test-quickstart prepare
/Users/albertsko/.cache/sbxr/e2e/images/linux-arm64
+ p=0
+ timeout 35m mise run test:quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/dd16e0bc-74e5-4e8c-924a-91016d1d90d0/scratchpad/v010/archive.c9lj4v/sbxr_0.1.0_darwin_arm64.tar.gz 149bbe3d03791c461eda71418d28954df2161f9e1fe35276effca4f6fa72958f
[test-quickstart] $ ~/dev/github.com/albertsko/sbxr-worktrees/v010/tasks/test-quickstart /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/dd16e0bc-74e5-4e8c-924a-91016d1d90d0/scratchpad/v010/archive.c9lj4v/sbxr_0.1.0_darwin_arm64.tar.gz 149bbe3d03791c461eda71418d28954df2161f9e1fe35276effca4f6fa72958f
Quickstart: Darwin/arm64 archive=sbxr_0.1.0_darwin_arm64.tar.gz sha256=149bbe3d03791c461eda71418d28954df2161f9e1fe35276effca4f6fa72958f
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
--- PASS: TestQuickstart (41.06s)
PASS
ok  	command-line-arguments	41.331s
+ q=0
+ echo 'prepare=0 quickstart=0'
prepare=0 quickstart=0
+ exit 0
+ rm -rf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/dd16e0bc-74e5-4e8c-924a-91016d1d90d0/scratchpad/v010/dockerqs.IM10QP

Verdict: PASS. Prepare and archive test exited 0. Default launchd service confirmed absent after tests.
