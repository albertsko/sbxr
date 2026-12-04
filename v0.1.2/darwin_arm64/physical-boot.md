Run: 47305507823
Tag: v0.1.2
Commit: 08c6495c7645d4d86772f202194e3f0fdfbae4c4
record.json SHA-256: 7a06215be7cf6a7a42105640c576327125f0de974e196b1b259e0cdb13151003
Darwin archive SHA-256: 7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536

W8 (decisions 0012, 0014): coordinator gh run download 47305507823 -n candidate. CLI transfer only, not a browser/Gatekeeper verdict. No quarantine removal.
Verified: candidate artifact zip SHA-256 b107394fefb7fa2b63caef01b9c0796a6f34385b7c64246518d99d5b89eaf185 equals the digest logged by the assemble job; record.json digest, tag, commit, run, linux-rcodesign, archive digest from record and archive copy checked before extraction.
+ sw_vers
ProductName:		macOS
ProductVersion:		27.2.1
BuildVersion:		26B131
+ uname -m
arm64
+ sysctl -n hw.model
Mac16,8
+ xattr -l /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/candidate/sbxr_0.1.2_darwin_arm64.tar.gz
com.apple.provenance: 
+ xattr -l /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz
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
+ p=/Users/albertsko/.ar-I4PUq4
+ crane=/Users/albertsko/.local/share/mise/installs/aqua-google-go-containerregistry/0.22.1/crane
+ img=/Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar
+ export DOCKER_CONFIG=/Users/albertsko/.ar-I4PUq4/d
+ DOCKER_CONFIG=/Users/albertsko/.ar-I4PUq4/d
+ mkdir -m 700 /Users/albertsko/.ar-I4PUq4/d
+ echo '{"cliPluginsExtraDirs":["/opt/homebrew/lib/docker/cli-plugins"],"auths":{"unused.invalid":{}}}'
+ trap cleanup EXIT
+ timeout 5m mise run release:inspect-darwin /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz 7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536
[release:inspect-darwin] $ ~/dev/github.com/albertsko/sbxr-worktrees/v012/tasks/release/inspect-darwin /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz 7ae2add81d2d8ec641452b8ffb6c24a7c24173e0337fb47d634465b903179536
Signature=adhoc
261b6d70c2ccb20432438c37ac90d3ff14741e151823bfa11180f0c779b5366a  /var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.h8o8jzXv3G/bin/sbxr
Signature=adhoc
68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22  /var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.h8o8jzXv3G/libexec/sbxr/libkrun.1.dylib
Signature=adhoc
d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27  /var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.h8o8jzXv3G/libexec/sbxr/sbxr-keychain-helper
Executable=/private/var/folders/6d/wrk9z2y50kd3mzffcmg1fwmw0000gn/T/tmp.h8o8jzXv3G/bin/sbxr
warning: Specifying ':' in the path is deprecated and will not work in a future release
MH_MAGIC_64    ARM64        ALL  0x00      BUNDLE    17       1952   NOUNDEFS DYLDLINK TWOLEVEL MH_HAS_TLV_DESCRIPTORS
+ tar -xzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz -C /Users/albertsko/.ar-I4PUq4
+ xattr -lr /Users/albertsko/.ar-I4PUq4/bin /Users/albertsko/.ar-I4PUq4/libexec
/Users/albertsko/.ar-I4PUq4/bin/sbxr: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/bin: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/kernel-NOTICE.txt: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/libkrun.1.dylib: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/manifest.json: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/initramfs.cpio: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/root.ext4: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/kernel: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec/sbxr: com.apple.provenance: 
/Users/albertsko/.ar-I4PUq4/libexec: com.apple.provenance: 
+ for f in bin/sbxr libexec/sbxr/{sbxr-keychain-helper,libkrun.1.dylib}
+ codesign --verify --strict /Users/albertsko/.ar-I4PUq4/bin/sbxr
+ codesign -d --entitlements :- /Users/albertsko/.ar-I4PUq4/bin/sbxr
Executable=/Users/albertsko/.ar-I4PUq4/bin/sbxr
warning: Specifying ':' in the path is deprecated and will not work in a future release
<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "https://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>com.apple.security.hypervisor</key><true/></dict></plist>
+ otool -L /Users/albertsko/.ar-I4PUq4/bin/sbxr
/Users/albertsko/.ar-I4PUq4/bin/sbxr:
	/usr/lib/libSystem.B.dylib (compatibility version 0.0.0, current version 0.0.0)
	/usr/lib/libresolv.9.dylib (compatibility version 0.0.0, current version 0.0.0)
	/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation (compatibility version 0.0.0, current version 0.0.0)
	/System/Library/Frameworks/Security.framework/Versions/A/Security (compatibility version 0.0.0, current version 0.0.0)
++ shasum -a 256 /Users/albertsko/.ar-I4PUq4/bin/sbxr
++ cut '-d ' -f1
+ installed=261b6d70c2ccb20432438c37ac90d3ff14741e151823bfa11180f0c779b5366a
++ tar -xOzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz bin/sbxr
++ shasum -a 256
++ cut '-d ' -f1
+ member=261b6d70c2ccb20432438c37ac90d3ff14741e151823bfa11180f0c779b5366a
+ [[ 261b6d70c2ccb20432438c37ac90d3ff14741e151823bfa11180f0c779b5366a == 261b6d70c2ccb20432438c37ac90d3ff14741e151823bfa11180f0c779b5366a ]]
+ for f in bin/sbxr libexec/sbxr/{sbxr-keychain-helper,libkrun.1.dylib}
+ codesign --verify --strict /Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper
+ codesign -d --entitlements :- /Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper
Executable=/Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper
warning: Specifying ':' in the path is deprecated and will not work in a future release
+ otool -L /Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper:
	/usr/lib/libSystem.B.dylib (compatibility version 0.0.0, current version 0.0.0)
	/usr/lib/libresolv.9.dylib (compatibility version 0.0.0, current version 0.0.0)
++ shasum -a 256 /Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper
++ cut '-d ' -f1
+ installed=d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27
++ tar -xOzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz libexec/sbxr/sbxr-keychain-helper
++ shasum -a 256
++ cut '-d ' -f1
+ member=d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27
+ [[ d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27 == d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27 ]]
+ for f in bin/sbxr libexec/sbxr/{sbxr-keychain-helper,libkrun.1.dylib}
+ codesign --verify --strict /Users/albertsko/.ar-I4PUq4/libexec/sbxr/libkrun.1.dylib
+ codesign -d --entitlements :- /Users/albertsko/.ar-I4PUq4/libexec/sbxr/libkrun.1.dylib
Executable=/Users/albertsko/.ar-I4PUq4/libexec/sbxr/libkrun.1.dylib
warning: Specifying ':' in the path is deprecated and will not work in a future release
+ otool -L /Users/albertsko/.ar-I4PUq4/libexec/sbxr/libkrun.1.dylib
/Users/albertsko/.ar-I4PUq4/libexec/sbxr/libkrun.1.dylib:
	/System/Library/Frameworks/Hypervisor.framework/Versions/A/Hypervisor (compatibility version 1.0.0, current version 210.6.2)
	/usr/lib/libiconv.2.dylib (compatibility version 7.0.0, current version 7.0.0)
	/usr/lib/libSystem.B.dylib (compatibility version 1.0.0, current version 1351.0.0)
++ shasum -a 256 /Users/albertsko/.ar-I4PUq4/libexec/sbxr/libkrun.1.dylib
++ cut '-d ' -f1
+ installed=68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22
++ tar -xOzf /private/tmp/claude-501/-Users-albertsko-dev-github-com-albertsko-sbxr/b6d66942-7a3f-451e-bc70-bcd96d32947d/scratchpad/v012/archive.9bLQgR/sbxr_0.1.2_darwin_arm64.tar.gz libexec/sbxr/libkrun.1.dylib
++ shasum -a 256
++ cut '-d ' -f1
+ member=68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22
+ [[ 68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22 == 68a23b48726847512e9e03b4c18f4f18e8c5fc0a33f3309eaf40fbd66f112b22 ]]
+ export 'PATH=/Users/albertsko/.ar-I4PUq4/bin:/Users/albertsko/.local/share/mise/installs/go/1.27.4/bin:/Users/albertsko/.local/share/mise/installs/github-golangci-golangci-lint/2.15.0:/Users/albertsko/.local/share/mise/installs/github-goreleaser-goreleaser/2.20.2:/Users/albertsko/.local/share/mise/installs/github-jdx-hk/2.12.0:/Users/albertsko/.local/share/mise/installs/github-jdx-jactionlint/2.6.0:/Users/albertsko/.local/share/mise/installs/github-koalaman-shellcheck/0.11.0:/Users/albertsko/.local/share/mise/installs/github-mvdan-sh/3.14.1:/Users/albertsko/.local/share/mise/installs/github-oxc-project-oxc/0.78.0:/Users/albertsko/.local/bin:/Users/albertsko/.local/share/pnpm/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/System/Cryptexes/App/usr/bin:/usr/bin:/bin:/usr/sbin:/sbin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/local/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/appleinternal/bin:/pkg/env/global/bin:/Library/Apple/usr/bin:/Applications/VMware Fusion.app/Contents/Public:/Applications/Ghostty.app/Contents/MacOS:/Users/albertsko/go/bin:/opt/homebrew/opt/mise/bin' HOME=/Users/albertsko/.ar-I4PUq4/h XDG_CONFIG_HOME=/Users/albertsko/.ar-I4PUq4/h/.config XDG_CACHE_HOME=/Users/albertsko/.ar-I4PUq4/k XDG_RUNTIME_DIR=/Users/albertsko/.ar-I4PUq4/r XDG_STATE_HOME=/Users/albertsko/.ar-I4PUq4/s XDG_DATA_HOME=/Users/albertsko/.ar-I4PUq4/data
+ PATH='/Users/albertsko/.ar-I4PUq4/bin:/Users/albertsko/.local/share/mise/installs/go/1.27.4/bin:/Users/albertsko/.local/share/mise/installs/github-golangci-golangci-lint/2.15.0:/Users/albertsko/.local/share/mise/installs/github-goreleaser-goreleaser/2.20.2:/Users/albertsko/.local/share/mise/installs/github-jdx-hk/2.12.0:/Users/albertsko/.local/share/mise/installs/github-jdx-jactionlint/2.6.0:/Users/albertsko/.local/share/mise/installs/github-koalaman-shellcheck/0.11.0:/Users/albertsko/.local/share/mise/installs/github-mvdan-sh/3.14.1:/Users/albertsko/.local/share/mise/installs/github-oxc-project-oxc/0.78.0:/Users/albertsko/.local/bin:/Users/albertsko/.local/share/pnpm/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/System/Cryptexes/App/usr/bin:/usr/bin:/bin:/usr/sbin:/sbin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/local/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/bin:/var/run/com.apple.security.cryptexd/codex.system/bootstrap/usr/appleinternal/bin:/pkg/env/global/bin:/Library/Apple/usr/bin:/Applications/VMware Fusion.app/Contents/Public:/Applications/Ghostty.app/Contents/MacOS:/Users/albertsko/go/bin:/opt/homebrew/opt/mise/bin'
+ HOME=/Users/albertsko/.ar-I4PUq4/h
+ XDG_CONFIG_HOME=/Users/albertsko/.ar-I4PUq4/h/.config
+ XDG_CACHE_HOME=/Users/albertsko/.ar-I4PUq4/k
+ XDG_RUNTIME_DIR=/Users/albertsko/.ar-I4PUq4/r
+ XDG_STATE_HOME=/Users/albertsko/.ar-I4PUq4/s
+ XDG_DATA_HOME=/Users/albertsko/.ar-I4PUq4/data
+ mkdir -p -m 700 /Users/albertsko/.ar-I4PUq4/h /Users/albertsko/.ar-I4PUq4/h/.config /Users/albertsko/.ar-I4PUq4/k /Users/albertsko/.ar-I4PUq4/r /Users/albertsko/.ar-I4PUq4/s /Users/albertsko/.ar-I4PUq4/data
++ command -v sbxr
+ [[ /Users/albertsko/.ar-I4PUq4/bin/sbxr == /Users/albertsko/\.ar\-I4PUq4/bin/sbxr ]]
+ inited=1
+ timeout 60 sbxr init
+------------------------------------------+----+-------+
|CONFIG                                    |UNIT|RUNNING|
+------------------------------------------+----+-------+
|/Users/albertsko/.ar-I4PUq4/h/.config/sbxr|true|true   |
+------------------------------------------+----+-------+
+ timeout 60 sbxr doctor --json
{"checks":[{"name":"kvm_access","status":"skipped","detail":"/dev/kvm is required only on Linux"},{"name":"hypervisor_entitlement","status":"pass","detail":"com.apple.security.hypervisor is enabled"},{"name":"keychain_helper","status":"pass","detail":"version 2, protocol 1, sha256 d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27, path /Users/albertsko/.ar-I4PUq4/libexec/sbxr/sbxr-keychain-helper"},{"name":"socket_path_length","status":"pass","detail":"/Users/albertsko/.ar-I4PUq4/h/.sbxr/run/daemon.sock"},{"name":"docker_context_conflicts","status":"pass","detail":"no conflicting sbxr Docker contexts"}]}
+ launchctl print gui/501/dev.sbxr.daemon
+ grep -E 'program =|state =|pid =|path ='
	path = /Users/albertsko/.ar-I4PUq4/h/Library/LaunchAgents/dev.sbxr.daemon.plist
	state = running
	program = /Users/albertsko/.ar-I4PUq4/bin/sbxr
	stdout path = /Users/albertsko/.ar-I4PUq4/s/sbxr/daemon.log
	stderr path = /Users/albertsko/.ar-I4PUq4/s/sbxr/daemon.log
	pid = 31573
		state = active
		state = active
++ ipconfig getifaddr en0
+ ip=<lan-ip>
++ perl -MIO::Socket::INET -e 'print IO::Socket::INET->new(LocalAddr=>$ARGV[0],LocalPort=>0,Listen=>1)->sockport' <lan-ip>
+ mirror=<lan-ip>:56164
+ regpid=31584
+ timeout 10 curl -qfsS --retry 4 --retry-connrefused http://<lan-ip>:56164/v2/
+ /Users/albertsko/.local/share/mise/installs/aqua-google-go-containerregistry/0.22.1/crane registry serve --address <lan-ip>:56164
curl: (7) Failed to connect to <lan-ip> port 56164 after 1 ms: Couldn't connect to server
++ shasum -a 256 /Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar
++ cut '-d ' -f1
++ cat /Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar.sha256
+ test 4f0be064bda2be304b5ce0befd30e12562aee08adbb63a15eed3aa0af48ba0c5 = 4f0be064bda2be304b5ce0befd30e12562aee08adbb63a15eed3aa0af48ba0c5
+ timeout 30 /Users/albertsko/.local/share/mise/installs/aqua-google-go-containerregistry/0.22.1/crane push --insecure /Users/albertsko/.cache/sbxr/e2e/images/linux-arm64/5099b89d7666cc2186cad769ddc262ddc7c335b33f5fe79f9ffe50a01282b23e.tar <lan-ip>:56164/library/hello-world:latest
2026/12/04 11:20:43 pushed blob: sha256:eb84fdc6f2a3a064445bb2a2fbc89c515666c428d6c96b6ab68a4cd218819688
2026/12/04 11:20:43 pushed blob: sha256:58dee6a49ef1c01bb8a00180d70f55b3527c8e7326a05b3c5135c4ff60cfb6d6
2026/12/04 11:20:43 <lan-ip>:56164/library/hello-world:latest: digest: sha256:ace34b4893efd63ddc8c0490e51c1d601e1ef5ebbe435e0d2e14dce12e9c4aac size: 424
<lan-ip>:56164/library/hello-world@sha256:ace34b4893efd63ddc8c0490e51c1d601e1ef5ebbe435e0d2e14dce12e9c4aac
+ cfg=/Users/albertsko/.ar-I4PUq4/h/.config/sbxr
+ mkdir -p /Users/albertsko/.ar-I4PUq4/h/.config/sbxr/hosts
+ printf 'version: 1\nca_key_store: file\nregistry_mirrors:\n  - http://%s\negress:\n  allow:\n    - %s/32\n' <lan-ip>:56164 <lan-ip>
+ install -m 0600 /dev/null /Users/albertsko/.ar-I4PUq4/h/.config/sbxr/example-token
+ openssl rand -hex 24
+ cat /Users/albertsko/.ar-I4PUq4/h/.config/sbxr/hosts/archive.yaml
version: 1
ca_key_store: file
registry_mirrors:
  - http://<lan-ip>:56164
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
+ timeout 60 sbxr cred add example --host archive --domain api.example.com --header Authorization --template 'Bearer {{secret}}' --file /Users/albertsko/.ar-I4PUq4/h/.config/sbxr/example-token
Added credential "example" for host archive
+ cat /Users/albertsko/.ar-I4PUq4/h/.config/sbxr/hosts/archive.yaml
# yaml-language-server: $schema=https://schemas.sbxr.dev/v1/host.json
version: 1
registry_mirrors:
- http://<lan-ip>:56164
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
      path: /Users/albertsko/.ar-I4PUq4/h/.config/sbxr/example-token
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
|pending_publication|file        |file         |1         |0        |BF9D5E123B6F4D4279E9DA554FA5B5823AB744FC910F65DC65F57D9A35E701F9|pending_publication|start the host VM and wait for container trust publication|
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
 ID: 7d0b43b9-53a9-4e85-b252-4e9bd34fd7ac
 Docker Root Dir: /var/lib/docker
 Debug Mode: false
 Experimental: false
 Insecure Registries:
  <lan-ip>:56164
 Registry Mirrors:
  http://<lan-ip>:56164/
 Live Restore Enabled: false
 Firewall Backend: iptables
  EnableUserlandProxy: true
  UserlandProxyPath: /usr/bin/docker-proxy

WARNING: No swap limit support

real	0m6.958s
user	0m0.030s
sys	0m0.059s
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
|archive|running|applied|-              |950.0 MiB|
+-------+-------+-------+---------------+---------+
+-------+----------------+---------------------------------------+---------+--------+---------------------------+--------+-------+
|IDLE   |REASON          |ACTIVITY                               |REMAINING|DEADLINE|LAST WAKE                  |DURATION|ATTEMPT|
+-------+----------------+---------------------------------------+---------+--------+---------------------------+--------+-------+
|unknown|guest_incomplete|egress_tcp:1,guest_docker_connections:1|-        |-       |2026-12-04T10:20:50.732074Z|6.748s  |ready  |
+-------+----------------+---------------------------------------+---------+--------+---------------------------+--------+-------+
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|CA PHASE|ACTIVE STORE|DESIRED STORE|GENERATION|PUBLISHED|FINGERPRINT                                                     |REASON|FIX|
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|active  |file        |file         |1         |1        |BF9D5E123B6F4D4279E9DA554FA5B5823AB744FC910F65DC65F57D9A35E701F9|      |   |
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
|off |none  |        |-        |-       |2026-12-04T10:20:50.732074Z|6.748s  |ready  |
+----+------+--------+---------+--------+---------------------------+--------+-------+
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|CA PHASE|ACTIVE STORE|DESIRED STORE|GENERATION|PUBLISHED|FINGERPRINT                                                     |REASON|FIX|
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
|active  |file        |file         |1         |1        |BF9D5E123B6F4D4279E9DA554FA5B5823AB744FC910F65DC65F57D9A35E701F9|      |   |
+--------+------------+-------------+----------+---------+----------------------------------------------------------------+------+---+
+ timeout 90 sbxr host remove archive --yes
Removed host archive
+ [[ -n 1 ]]
+ launchctl print gui/501/dev.sbxr.daemon
+ grep -F 'program = /Users/albertsko/.ar-I4PUq4/bin/sbxr'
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
+ [[ -n 31584 ]]
+ kill 31584
+ wait 31584
+ pgrep -f '^/Users/albertsko/.ar-I4PUq4/bin/sbxr'
+ rm -rf /Users/albertsko/.ar-I4PUq4
+ [[ ! -e /Users/albertsko/.ar-I4PUq4 ]]
+ echo 'physical exit=0'
physical exit=0
+ exit 0

Verdict: PASS. Exact documented step order (file CA store and registry configured before creation, cred add after host creation). Cold docker info 6.958 s (real), hello-world exit 0. Archive and copy carry only com.apple.provenance, no com.apple.quarantine (W8). No Gatekeeper change or re-sign. Final cleanup passed.
