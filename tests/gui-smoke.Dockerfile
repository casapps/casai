FROM alpine:3.25

RUN apk add --no-cache weston weston-backend-headless weston-shell-desktop xvfb

ENTRYPOINT ["/bin/sh", "-ec"]
