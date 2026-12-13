FROM ubuntu:26.04

RUN --mount=type=bind,source=install.sh,target=/install.sh bash /install.sh

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
