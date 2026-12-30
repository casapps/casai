FROM alpine:3.25

RUN apk add --no-cache libstdc++ mesa-vulkan-swrast mesa-gl vulkan-loader \
    wayland-libs-client weston weston-backend-headless weston-shell-desktop xvfb su-exec

ENTRYPOINT ["/bin/sh", "-ec"]
