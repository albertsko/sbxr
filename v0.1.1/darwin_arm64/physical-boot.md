Run: 47211398197
Tag: v0.1.1
Commit: a56abc7aab5640416ee26abde75d782dbc2eb4e8
record.json SHA-256: f5df737205297f2d0d42074ea08c2340454f18912f713b8fcb05d7116400d3c3
Darwin archive SHA-256: f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6

W8 (decisions 0012, 0013): coordinator gh run download 47211398197 -n candidate. CLI transfer only, not a browser/Gatekeeper verdict. No quarantine removal.
Verified: candidate artifact zip SHA-256 3602b509a263fd8f28dd53bc81cdec85e3236e4e83cd6bd880dc8c8110e666a3 equals the digest logged by the assemble job; record.json digest, tag, commit, run, linux-rcodesign, archive digest from record and archive copy checked before extraction.
+ sw_vers
ProductName:		macOS
ProductVersion:		27.2.1
BuildVersion:		26B131
+ uname -m
arm64
+ sysctl -n hw.model
Mac16,8
+ xattr -l /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/candidate/sbxr_0.1.1_darwin_arm64.tar.gz
com.apple.provenance: 
+ xattr -l /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz
com.apple.provenance: 
++ id -u
+ dom=gui/501
+ svc=gui/501/dev.sbxr.daemon
+ launchctl print gui/501
+ launchctl print gui/501/dev.sbxr.daemon
Bad request.
Could not find service "dev.sbxr.daemon" in domain for user gui: 501
+ [[ -e /Users/albertsko/Library/LaunchAgents/dev.sbxr.daemon.plist ]]
++ mktemp -d /Users/albertsko/.ar-XXXXXX
+ p=/Users/albertsko/.ar-hpnj3Q
+ crane=/Users/albertsko/.local/share/mise/installs/aqua-google-go-containerregistry/0.22.1/crane
+ img=/Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar
+ export DOCKER_CONFIG=/Users/albertsko/.ar-hpnj3Q/d
+ DOCKER_CONFIG=/Users/albertsko/.ar-hpnj3Q/d
+ mkdir -m 700 /Users/albertsko/.ar-hpnj3Q/d
+ echo '{"cliPluginsExtraDirs":["/opt/homebrew/lib/docker/cli-plugins"],"auths":{"unused.invalid":{}}}'
+ trap cleanup EXIT
+ timeout 5m mise run release:inspect-darwin /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6
[release:inspect-darwin] $ ~/dev/github.com/albertsko/sbxr-worktrees/v011/tasks/release/inspect-darwin /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz f967a27283138eb73ce4f24cb8418aaeb0ccd4db161b18fabddee11adda097e6
Signature=adhoc
279d8830c98e101135ef2d344fa3a72e707ef72a0e803a2573aa5e284288eeb6  /var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.qLGyYU0cSp/bin/sbxr
Signature=adhoc
68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22  /var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.qLGyYU0cSp/libexec/sbxr/libkrun.1.dylib
Signature=adhoc
d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27  /var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.qLGyYU0cSp/libexec/sbxr/sbxr-keychain-helper
Executable=/private/var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.qLGyYU0cSp/bin/sbxr
warning: Specifying ':' in the path is deprecated and will not work in a future release
MH_MAGIC_64    ARM64        ALL  0x00      BUNDLE    17       1952   NOUNDEFS DYLDLINK TWOLEVEL MH_HAS_TLV_DESCRIPTORS
+ tar -xzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz -C /Users/albertsko/.ar-hpnj3Q
+ xattr -lr /Users/albertsko/.ar-hpnj3Q/bin /Users/albertsko/.ar-hpnj3Q/libexec
/Users/albertsko/.ar-hpnj3Q/bin/sbxr: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/bin: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/kernel-NOTICE.txt: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/libkrun.1.dylib: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/manifest.json: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/initramfs.cpio: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/root.ext4: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/kernel: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr: com.apple.provenance: 
/Users/albertsko/.ar-hpnj3Q/libexec: com.apple.provenance: 
+ for f in bin/sbxr libexec/sbxr/{sbxr-keychain-helper,libkrun.1.dylib}
+ codesign --verify --strict /Users/albertsko/.ar-hpnj3Q/bin/sbxr
+ codesign -d --entitlements :- /Users/albertsko/.ar-hpnj3Q/bin/sbxr
Executable=/Users/albertsko/.ar-hpnj3Q/bin/sbxr
warning: Specifying ':' in the path is deprecated and will not work in a future release
<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "https://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>com.apple.security.hypervisor</key><true/></dict></plist>
+ otool -L /Users/albertsko/.ar-hpnj3Q/bin/sbxr
/Users/albertsko/.ar-hpnj3Q/bin/sbxr:
	/usr/lib/libSystem.B.dylib (compatibility version 0.0.0, current version 0.0.0)
	/usr/lib/libresolv.9.dylib (compatibility version 0.0.0, current version 0.0.0)
	/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation (compatibility version 0.0.0, current version 0.0.0)
	/System/Library/Frameworks/Security.framework/Versions/A/Security (compatibility version 0.0.0, current version 0.0.0)
++ shasum -a 256 /Users/albertsko/.ar-hpnj3Q/bin/sbxr
++ cut '-d ' -f1
+ installed=279d8830c98e101135ef2d344fa3a72e707ef72a0e803a2573aa5e284288eeb6
++ tar -xOzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz bin/sbxr
++ shasum -a 256
++ cut '-d ' -f1
+ member=279d8830c98e101135ef2d344fa3a72e707ef72a0e803a2573aa5e284288eeb6
+ [[ 279d8830c98e101135ef2d344fa3a72e707ef72a0e803a2573aa5e284288eeb6 == 279d8830c98e101135ef2d344fa3a72e707ef72a0e803a2573aa5e284288eeb6 ]]
+ for f in bin/sbxr libexec/sbxr/{sbxr-keychain-helper,libkrun.1.dylib}
+ codesign --verify --strict /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper
+ codesign -d --entitlements :- /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper
Executable=/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper
warning: Specifying ':' in the path is deprecated and will not work in a future release
+ otool -L /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper:
	/usr/lib/libSystem.B.dylib (compatibility version 0.0.0, current version 0.0.0)
	/usr/lib/libresolv.9.dylib (compatibility version 0.0.0, current version 0.0.0)
++ shasum -a 256 /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper
++ cut '-d ' -f1
+ installed=d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27
++ tar -xOzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz libexec/sbxr/sbxr-keychain-helper
++ shasum -a 256
++ cut '-d ' -f1
+ member=d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27
+ [[ d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27 == d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27 ]]
+ for f in bin/sbxr libexec/sbxr/{sbxr-keychain-helper,libkrun.1.dylib}
+ codesign --verify --strict /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/libkrun.1.dylib
+ codesign -d --entitlements :- /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/libkrun.1.dylib
Executable=/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/libkrun.1.dylib
warning: Specifying ':' in the path is deprecated and will not work in a future release
+ otool -L /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/libkrun.1.dylib
/Users/albertsko/.ar-hpnj3Q/libexec/sbxr/libkrun.1.dylib:
	/System/Library/Frameworks/Hypervisor.framework/Versions/A/Hypervisor (compatibility version 1.0.0, current version 210.6.2)
	/usr/lib/libiconv.2.dylib (compatibility version 7.0.0, current version 7.0.0)
	/usr/lib/libSystem.B.dylib (compatibility version 1.0.0, current version 1351.0.0)
++ shasum -a 256 /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/libkrun.1.dylib
++ cut '-d ' -f1
+ installed=68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22
++ tar -xOzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/8da49584-f792-4e14-bd18-3ba9ead40866/scratchpad/v011/archive.Z2keES/sbxr_0.1.1_darwin_arm64.tar.gz libexec/sbxr/libkrun.1.dylib
++ shasum -a 256
++ cut '-d ' -f1
+ member=68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22
+ [[ 68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22 == 68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22 ]]
+ export 'PATH=/Users/albertsko/.ar-hpnj3Q/bin:/Users/albertsko/.local/share/mise/installs/go/1.27.4/bin:/Users/albertsko/.local/share/mise/installs/github-golangci-golangci-lint/2.15.0:/Users/albertsko/.local/share/mise/installs/github-goreleaser-goreleaser/2.20.2:/Users/albertsko/.local/share/mise/installs/github-jdx-hk/2.12.0:/Users/albertsko/.local/share/mise/installs/github-jdx-jactionlint/2.6.0:/Users/albertsko/.local/share/mise/installs/github-koalaman-shellcheck/0.11.0:/Users/albertsko/.local/share/mise/installs/github-mvdan-sh/3.14.1:/Users/albertsko/.local/share/mise/installs/github-oxc-project-oxc/0.78.0:/Users/albertsko/.local/bin:/Users/albertsko/.local/share/pnpm/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/System/Cryptexes/App/usr/bin:/usr/bin:/bin:/usr/sbin:/sbin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/local/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/appleinternal/bin:/pkg/env/global/bin:/Library/Apple/usr/bin:/Applications/VMware Fusion.app/Contents/Public:/Applications/Ghostty.app/Contents/MacOS:/Users/albertsko/go/bin:/opt/homebrew/opt/mise/bin' HOME=/Users/albertsko/.ar-hpnj3Q/h XDG_CONFIG_HOME=/Users/albertsko/.ar-hpnj3Q/h/.config XDG_CACHE_HOME=/Users/albertsko/.ar-hpnj3Q/k XDG_RUNTIME_DIR=/Users/albertsko/.ar-hpnj3Q/r XDG_STATE_HOME=/Users/albertsko/.ar-hpnj3Q/s XDG_DATA_HOME=/Users/albertsko/.ar-hpnj3Q/data
+ PATH='/Users/albertsko/.ar-hpnj3Q/bin:/Users/albertsko/.local/share/mise/installs/go/1.27.4/bin:/Users/albertsko/.local/share/mise/installs/github-golangci-golangci-lint/2.15.0:/Users/albertsko/.local/share/mise/installs/github-goreleaser-goreleaser/2.20.2:/Users/albertsko/.local/share/mise/installs/github-jdx-hk/2.12.0:/Users/albertsko/.local/share/mise/installs/github-jdx-jactionlint/2.6.0:/Users/albertsko/.local/share/mise/installs/github-koalaman-shellcheck/0.11.0:/Users/albertsko/.local/share/mise/installs/github-mvdan-sh/3.14.1:/Users/albertsko/.local/share/mise/installs/github-oxc-project-oxc/0.78.0:/Users/albertsko/.local/bin:/Users/albertsko/.local/share/pnpm/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/System/Cryptexes/App/usr/bin:/usr/bin:/bin:/usr/sbin:/sbin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/local/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/appleinternal/bin:/pkg/env/global/bin:/Library/Apple/usr/bin:/Applications/VMware Fusion.app/Contents/Public:/Applications/Ghostty.app/Contents/MacOS:/Users/albertsko/go/bin:/opt/homebrew/opt/mise/bin'
+ HOME=/Users/albertsko/.ar-hpnj3Q/h
+ XDG_CONFIG_HOME=/Users/albertsko/.ar-hpnj3Q/h/.config
+ XDG_CACHE_HOME=/Users/albertsko/.ar-hpnj3Q/k
+ XDG_RUNTIME_DIR=/Users/albertsko/.ar-hpnj3Q/r
+ XDG_STATE_HOME=/Users/albertsko/.ar-hpnj3Q/s
+ XDG_DATA_HOME=/Users/albertsko/.ar-hpnj3Q/data
+ mkdir -p -m 700 /Users/albertsko/.ar-hpnj3Q/h /Users/albertsko/.ar-hpnj3Q/h/.config /Users/albertsko/.ar-hpnj3Q/k /Users/albertsko/.ar-hpnj3Q/r /Users/albertsko/.ar-hpnj3Q/s /Users/albertsko/.ar-hpnj3Q/data
++ command -v sbxr
+ [[ /Users/albertsko/.ar-hpnj3Q/bin/sbxr == /Users/albertsko/\.ar\-hpnj3Q/bin/sbxr ]]
+ inited=1
+ timeout 60 sbxr init
+------------------------------------------+----+-------+
|CONFIG                                    |UNIT|RUNNING|
+------------------------------------------+----+-------+
|/Users/albertsko/.ar-hpnj3Q/h/.config/sbxr|true|true   |
+------------------------------------------+----+-------+
+ timeout 60 sbxr doctor --json
{"checks":[{"name":"kvm_access","status":"skipped","detail":"/dev/kvm is required only on Linux"},{"name":"hypervisor_entitlement","status":"pass","detail":"com.apple.security.hypervisor is enabled"},{"name":"keychain_helper","status":"pass","detail":"version 2, protocol 1, sha256 d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27, path /Users/albertsko/.ar-hpnj3Q/libexec/sbxr/sbxr-keychain-helper"},{"name":"socket_path_length","status":"pass","detail":"/Users/albertsko/.ar-hpnj3Q/h/.sbxr/run/daemon.sock"},{"name":"docker_context_conflicts","status":"pass","detail":"no conflicting sbxr Docker contexts"}]}
+ launchctl print gui/501/dev.sbxr.daemon
+ grep -E 'program =|state =|pid =|path ='
	path = /Users/albertsko/.ar-hpnj3Q/h/Library/LaunchAgents/dev.sbxr.daemon.plist
	state = running
	program = /Users/albertsko/.ar-hpnj3Q/bin/sbxr
	stdout path = /Users/albertsko/.ar-hpnj3Q/s/sbxr/daemon.log
	stderr path = /Users/albertsko/.ar-hpnj3Q/s/sbxr/daemon.log
	pid = 85876
		state = active
		state = active
++ ipconfig getifaddr en0
+ ip=<lan-ip>
++ perl -MIO::Socket::INET -e 'print IO::Socket::INET->new(LocalAddr=>$ARGV[0],LocalPort=>0,Listen=>1)->sockport' <lan-ip>
+ mirror=<lan-ip>:56646
+ regpid=85886
+ timeout 10 curl -qfsS --retry 4 --retry-connrefused http://<lan-ip>:56646/v2/
+ /Users/albertsko/.local/share/mise/installs/aqua-google-go-containerregistry/0.22.1/crane registry serve --address <lan-ip>:56646
curl: (7) Failed to connect to <lan-ip> port 56646 after 1 ms: Couldn't connect to server
++ shasum -a 256 /Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar
++ cut '-d ' -f1
++ cat /Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar.sha256
+ test 4f0be064bda2be304b5ce0befd30e12562aee08adbb63a15eed3aa0af48ba0c5 = 4f0be064bda2be304b5ce0befd30e12562aee08adbb63a15eed3aa0af48ba0c5
+ timeout 30 /Users/albertsko/.local/share/mise/installs/aqua-google-go-containerregistry/0.22.1/crane push --insecure /Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar <lan-ip>:56646/library/hello-world:latest
2026/12/03 23:18:44 pushed blob: sha256:58dee6a49ef1c01bb8a00180d70f55b3527c8e7326a05b3c5135c4ff60cfb6d6
2026/12/03 23:18:44 pushed blob: sha256:eb84fdc6f2a3a064445bb2a2fbc89c515666c428d6c96b6ab68a4cd218819688
2026/12/03 23:18:44 <lan-ip>:56646/library/hello-world:latest: digest: sha256:ace34b4893efd63ddc8c0490e51c1d601e1ef5ebbe435e0d2e14dce12e9c4aac size: 424
<lan-ip>:56646/library/hello-world@sha256:ace34b4893efd63ddc8c0490e51c1d601e1ef5ebbe435e0d2e14dce12e9c4aac
+ cfg=/Users/albertsko/.ar-hpnj3Q/h/.config/sbxr
+ mkdir -p /Users/albertsko/.ar-hpnj3Q/h/.config/sbxr/hosts
+ printf 'version: 1\nca_key_store: file\nregistry_mirrors:\n  - http://%s\negress:\n  allow:\n    - %s/32\n' <lan-ip>:56646 <lan-ip>
+ install -m 0600 /dev/null /Users/albertsko/.ar-hpnj3Q/h/.config/sbxr/example-token
+ openssl rand -hex 24
+ cat /Users/albertsko/.ar-hpnj3Q/h/.config/sbxr/hosts/archive.yaml
version: 1
ca_key_store: file
registry_mirrors:
  - http://<lan-ip>:56646
egress:
  allow:
    - <lan-ip>/32
+ created=1
+ timeout 150 sbxr host create archive
+-------+-------+-------+---------------+--------+--------------+
|NAME   |STATE  |CONFIG |PUBLISHED PORTS|RESIDENT|DOCKER CONTEXT|
+-------+-------+-------+---------------+--------+--------------+
|archive|stopped|applied|-              |0 B     |sbxr-archive  |
+-------+-------+-------+---------------+--------+--------------+
+ timeout 60 sbxr cred add example --host archive --domain api.example.com --header Authorization --template 'Bearer {{secret}}' --file /Users/albertsko/.ar-hpnj3Q/h/.config/sbxr/example-token
Added credential "example" for host archive
+ cat /Users/albertsko/.ar-hpnj3Q/h/.config/sbxr/hosts/archive.yaml
# yaml-language-server: $schema=https://schemas.sbxr.dev/v1/host.json
version: 1
registry_mirrors:
- http://<lan-ip>:56646
egress:
  allow:
  - <lan-ip>/32
credentials:
- name: example
  domain: api.example.com
  header: Authorization
  template: Bearer {{secret}}
  source:
    file:
      path: /Users/albertsko/.ar-hpnj3Q/h/.config/sbxr/example-token
ca_key_store: file
+ timeout 90 sbxr host stop archive
+-------+-------+-------+---------------+--------+
|NAME   |STATE  |CONFIG |PUBLISHED PORTS|RESIDENT|
+-------+-------+-------+---------------+--------+
|archive|stopped|applied|-              |0 B     |
+-------+-------+-------+---------------+--------+
+----+------+--------+---------+--------+---------+--------+-------+
|IDLE|REASON|ACTIVITY|REMAINING|DEADLINE|LAST WAKE|DURATION|ATTEMPT|
+----+------+--------+---------+--------+---------+--------+-------+
|off |none  |        |-        |-       |-        |-       |-      |
+----+------+--------+---------+--------+---------+--------+-------+
+-------------------+------------+-------------+----------+---------+----------------------------------------------------------------+-------------------+----------------------------------------------------------+
|CA PHASE           |ACTIVE STORE|DESIRED STORE|GENERATION|PUBLISHED|FINGERPRINT                                                     |REASON             |FIX                                                       |
+-------------------+------------+-------------+----------+---------+----------------------------------------------------------------+-------------------+----------------------------------------------------------+
|pending_publication|file        |file         |1         |0        |1D0A969CAEB53E9B0347E87CCAAE90DF641666FC59C2DFDD1E36F6BD781809E9|pending_publication|start the host VM and wait for container trust publication|
+-------------------+------------+-------------+----------+---------+----------------------------------------------------------------+-------------------+----------------------------------------------------------+
+ timeout 150 docker --context sbxr-archive info
Client: Docker Engine - Community
 Version:    29.10.1
 Context:    sbxr-archive
 Debug Mode: false
 Plugins:
  buildx: Docker Buildx (Docker Inc.)
    Version:  v0.39.1
    Path:     /opt/homebrew/lib/docker/cli-plugins/docker-buildx
  compose: Docker Compose (Docker Inc.)
    Version:  5.8.1
    Path:     /opt/homebrew/lib/docker/cli-plugins/docker-compose

Server:
 Containers: 0
  Running: 0
  Paused: 0
  Stopped: 0
 Images: 0
 Server Version: 29.10.1
 Storage Driver: overlayfs
  driver-type: io.containerd.snapshotter.v1
 Logging Driver: json-file
 Cgroup Driver: systemd
 Cgroup Version: 2
 Plugins:
  Volume: local
  Network: bridge host ipvlan macvlan null overlay
  Log: awslogs fluentd gcplogs gelf journald json-file local splunk syslog
 CDI spec directories:
  /etc/cdi
  /var/run/cdi
 Swarm: inactive
 Runtimes: io.containerd.runc.v2 runc
 Default Runtime: runc
 Init Binary: docker-init
 containerd version: b7a25261e029d68978bbf290df0a62fc819b3c51
 runc version: v1.5.3-0-g46365c62
 init version: de40ad0
 Security Options:
  apparmor
   Profile: default
  seccomp
   Profile: builtin
  cgroupns
 Kernel Version: 6.18.65-sbxr.2
 Operating System: Ubuntu 26.04.1 LTS
 OSType: linux
 Architecture: aarch64
 CPUs: 2
 Total Memory: 1.946GiB
 Name: localhost.localdomain
 ID: ca0f0702-9e05-4071-a65c-b5a14f4481fa
 Docker Root Dir: /var/lib/docker
 Debug Mode: false
 Experimental: false
 Insecure Registries:
  <lan-ip>:56646
 Registry Mirrors:
  http://<lan-ip>:56646/
 Live Restore Enabled: false
 Firewall Backend: iptables
  EnableUserlandProxy: true
  UserlandProxyPath: /usr/bin/docker-proxy

WARNING: No swap limit support

real	0m8.162s
user	0m0.034s
sys	0m0.057s
+ echo 'docker info exit=0'
docker info exit=0
+ timeout 120 docker --context sbxr-archive run --rm hello-world
Unable to find image 'hello-world:latest' locally
latest: Pulling from library/hello-world
58dee6a49ef1: Pulling fs layer
58dee6a49ef1: Download complete
58dee6a49ef1: Pull complete
Digest: sha256:ace34b4893efd63ddc8c0490e51c1d601e1ef5ebbe435e0d2e14dce12e9c4aac
Status: Downloaded newer image for hello-world:latest

Hello from Docker!
This message shows that your installation appears to be working correctly.

To generate this message, Docker took the following steps:
 1. The Docker client contacted the Docker daemon.
 2. The Docker daemon pulled the "hello-world" image from the Docker Hub.
    (arm64v8)
 3. The Docker daemon created a new container from that image which runs the
    executable that produces the output you are currently reading.
 4. The Docker daemon streamed that output to the Docker client, which sent it
    to your terminal.

To try something more ambitious, you can run an Ubuntu container with:
 $ docker run -it ubuntu bash

Share images, automate workflows, and more with a free Docker ID:
 https://hub.docker.com/

For more examples and ideas, visit:
 https://docs.docker.com/get-started/

+ echo 'hello-world exit=0'
hello-world exit=0
+ sbxr host status archive
+-------+-------+-------+---------------+---------+
|NAME   |STATE  |CONFIG |PUBLISHED PORTS|RESIDENT |
+-------+-------+-------+---------------+---------+
|archive|running|applied|-              |767.0 MiB|
+-------+-------+-------+---------------+---------+
+-------+----------------+------------+---------+--------+---------------------------+--------+-------+
|IDLE   |REASON          |ACTIVITY    |REMAINING|DEADLINE|LAST WAKE                  |DURATION|ATTEMPT|
+-------+----------------+------------+---------+--------+---------------------------+--------+-------+
|unknown|guest_incomplete|egress_tcp:1|-        |-       |2026-12-03T22:18:52.763137Z|7.992s  |ready  |
+-------+----------------+------------+---------+--------+---------------------------+--------+-------+
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|CA PHASE|ACTIVE STORE|DESIRED STORE|GENERATION|PUBLISHED|FINGERPRINT                                                     |REASON|FIX|
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|active  |file        |file         |1         |1        |1D0A969CAEB53E9B0347E87CCAAE90DF641666FC59C2DFDD1E36F6BD781809E9|      |   |
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
+ cleanup
+ rc=0
+ set +e
+ [[ -n 1 ]]
+ timeout 90 sbxr host stop archive
+-------+-------+-------+---------------+--------+
|NAME   |STATE  |CONFIG |PUBLISHED PORTS|RESIDENT|
+-------+-------+-------+---------------+--------+
|archive|stopped|applied|-              |0 B     |
+-------+-------+-------+---------------+--------+
+----+------+--------+---------+--------+---------------------------+--------+-------+
|IDLE|REASON|ACTIVITY|REMAINING|DEADLINE|LAST WAKE                  |DURATION|ATTEMPT|
+----+------+--------+---------+--------+---------------------------+--------+-------+
|off |none  |        |-        |-       |2026-12-03T22:18:52.763137Z|7.992s  |ready  |
+----+------+--------+---------+--------+---------------------------+--------+-------+
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|CA PHASE|ACTIVE STORE|DESIRED STORE|GENERATION|PUBLISHED|FINGERPRINT                                                     |REASON|FIX|
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|active  |file        |file         |1         |1        |1D0A969CAEB53E9B0347E87CCAAE90DF641666FC59C2DFDD1E36F6BD781809E9|      |   |
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
+ timeout 90 sbxr host remove archive --yes
Removed host archive
+ [[ -n 1 ]]
+ launchctl print gui/501/dev.sbxr.daemon
+ grep -F 'program = /Users/albertsko/.ar-hpnj3Q/bin/sbxr'
+ launchctl bootout gui/501/dev.sbxr.daemon
+ (( i=0 ))
+ (( i<50 ))
+ launchctl print gui/501/dev.sbxr.daemon
+ sleep .1
+ (( i++ ))
+ (( i<50 ))
+ launchctl print gui/501/dev.sbxr.daemon
+ break
+ launchctl print gui/501/dev.sbxr.daemon
+ docker context inspect sbxr-archive
+ [[ -n 85886 ]]
+ kill 85886
+ wait 85886
+ pgrep -f '^/Users/albertsko/.ar-hpnj3Q/bin/sbxr'
+ rm -rf /Users/albertsko/.ar-hpnj3Q
+ [[ ! -e /Users/albertsko/.ar-hpnj3Q ]]
+ echo 'physical exit=0'
physical exit=0
+ exit 0

Verdict: PASS. Exact documented step order (file CA store and registry configured before creation, cred add after host creation). Cold docker info 8.162 s (real), hello-world exit 0. Archive and copy carry only com.apple.provenance, no com.apple.quarantine (W8). No Gatekeeper change or re-sign. Final cleanup passed.
