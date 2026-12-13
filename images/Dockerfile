FROM ubuntu:26.04 AS installed

RUN --mount=type=bind,source=install.sh,target=/install.sh bash /install.sh

# Ship only the filesystem covered by the final package inventory.
FROM scratch
COPY --from=installed / /
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
