# syntax=docker/dockerfile:1.29@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
FROM scratch AS bootstrap
ADD --chmod=0644 --checksum=sha256:427c064216761a1e72a8b30f0d954d08cb6e4435a82091fb865afd20c8497285 https://curl.se/ca/cacert-2026-11-05.pem /ca.pem

FROM ubuntu:26.04@sha256:d66b366dac61b575bee2aef07e9c26e8070096fbe84a3d4d3eb0da069b5d76db AS packages
ARG BUILDPLATFORM
ARG TARGETPLATFORM
RUN --mount=type=bind,from=bootstrap,target=/bootstrap \
    --mount=type=bind,from=relay,target=/relay,rw \
    --mount=type=bind,source=install-builder.sh,target=/install-builder.sh \
    test "$BUILDPLATFORM" = "$TARGETPLATFORM" && bash /install-builder.sh

FROM scratch
COPY --from=packages / /
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin LANG=C LC_ALL=C TZ=UTC
CMD ["/bin/bash"]
