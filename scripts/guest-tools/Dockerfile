# check=skip=InvalidDefaultArgInFrom
ARG GUEST_TOOLS_BUILDER
FROM ${GUEST_TOOLS_BUILDER}
ARG GUEST_TOOLS_PACKAGES
RUN apk add --no-cache ${GUEST_TOOLS_PACKAGES}
ARG GUEST_CRUN_VERSION
ARG GUEST_CRUN_SHA256
WORKDIR /build
# crun 1.24 releases exec before setting its terminal size. Apply the size first.
RUN <<'BUILD_CRUN'
set -eu
curl -fLsS "https://github.com/containers/crun/releases/download/${GUEST_CRUN_VERSION}/crun-${GUEST_CRUN_VERSION}.tar.gz" -o crun.tar.gz
echo "${GUEST_CRUN_SHA256}  crun.tar.gz" | sha256sum -c -
tar -xzf crun.tar.gz
cd "crun-${GUEST_CRUN_VERSION}"
patch -p1 <<'PATCH'
--- a/src/libcrun/container.c
+++ b/src/libcrun/container.c
@@ -4014,7 +4014,6 @@
   TEMP_FAILURE_RETRY (close (pipefd1));
   pipefd1 = -1;

-  TEMP_FAILURE_RETRY (write (pipefd0, &pid, sizeof (pid)));

   if (seccomp_fd >= 0)
     close_and_reset (&seccomp_fd);
@@ -4054,6 +4053,9 @@
             }
         }
     }
+
+  /* Set the initial terminal size before allowing the command to run. */
+  TEMP_FAILURE_RETRY (write (pipefd0, &pid, sizeof (pid)));

   ret = TEMP_FAILURE_RETRY (read (pipefd0, &ret_from_child, sizeof (ret_from_child)));
   if (ret != sizeof (ret_from_child))
PATCH
grep -Fq 'GIT_COMMIT_ID=$(git rev-parse --short HEAD)' configure
sed -i 's#GIT_COMMIT_ID=$(git rev-parse --short HEAD)#GIT_COMMIT_ID=$(git rev-parse --short HEAD 2>/dev/null || :)#' configure
./configure --enable-embedded-yajl --disable-systemd --disable-seccomp --disable-selinux \
    --disable-criu --disable-dl --disable-shared LDFLAGS=-static CRUN_LDFLAGS=-all-static
make -j"$(nproc)"
mkdir /out
cp crun /out/crun
BUILD_CRUN
ARG GUEST_E2FSPROGS_VERSION
ARG GUEST_E2FSPROGS_SHA256
RUN curl -fLsS "https://www.kernel.org/pub/linux/kernel/people/tytso/e2fsprogs/v${GUEST_E2FSPROGS_VERSION}/e2fsprogs-${GUEST_E2FSPROGS_VERSION}.tar.xz" -o e2fsprogs.tar.xz \
    && echo "${GUEST_E2FSPROGS_SHA256}  e2fsprogs.tar.xz" | sha256sum -c - \
    && tar -xJf e2fsprogs.tar.xz \
    && cd "e2fsprogs-${GUEST_E2FSPROGS_VERSION}" \
    && ./configure --disable-nls --disable-elf-shlibs --disable-fuse2fs --disable-uuidd \
        --enable-libuuid --enable-libblkid LDFLAGS=-static \
    && make -j"$(nproc)" \
    && make -C misc mke2fs.static \
    && cp misc/mke2fs.static /out/mke2fs
ARG TARGETARCH
RUN case "$TARGETARCH/$(uname -m)" in arm64/aarch64|amd64/x86_64) ;; *) exit 1 ;; esac \
    && for tool in /out/crun /out/mke2fs; do \
        readelf -h "$tool"; \
        if readelf -l "$tool" | grep INTERP; then exit 1; fi; \
        if readelf -d "$tool" | grep NEEDED; then exit 1; fi; \
    done
