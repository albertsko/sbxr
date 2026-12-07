# check=skip=InvalidDefaultArgInFrom
ARG UBUNTU_IMAGE
FROM ${UBUNTU_IMAGE}

COPY --chmod=0644 images/docker.asc /etc/apt/keyrings/docker.asc
RUN export DEBIAN_FRONTEND=noninteractive \
    && apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && . /etc/os-release \
    && printf '%s\n' 'Types: deb' 'URIs: https://download.docker.com/linux/ubuntu' \
        "Suites: ${VERSION_CODENAME}" 'Components: stable' \
        'Signed-By: /etc/apt/keyrings/docker.asc' > /etc/apt/sources.list.d/docker.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-buildx-plugin \
    && rm -rf /var/lib/apt/lists/* \
    && for upstream in docker-ce=moby/moby docker-ce-cli=docker/cli docker-buildx-plugin=docker/buildx; do \
        package="${upstream%%=*}" \
        && notice="/usr/share/doc/$package/copyright" \
        && if [ ! -s "$notice" ]; then \
            mkdir -p "/usr/share/doc/$package" \
            && printf '%s\n' 'Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/' \
                "Upstream-Name: $package" "Source: https://github.com/${upstream#*=}" '' \
                'Files: *' 'Copyright: Docker, Inc. and contributors' 'License: Apache-2.0' \
                ' See /usr/share/common-licenses/Apache-2.0.' > "$notice"; \
        fi; \
    done \
    && mkdir -p /usr/share/sbxr \
    && dpkg-query -W -f='${Package}\t${Version}\t${source:Package}\n' > /usr/share/sbxr/packages.tmp \
    && LC_ALL=C sort /usr/share/sbxr/packages.tmp > /usr/share/sbxr/packages.tsv \
    && rm /usr/share/sbxr/packages.tmp \
    && test -s "$(command -v dockerd)" \
    && test -s /usr/share/sbxr/packages.tsv

COPY --chmod=0644 LICENSES.md /usr/share/sbxr/LICENSES.md
ENTRYPOINT ["dockerd", "--host=unix:///var/run/docker.sock"]
