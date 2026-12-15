# Nomi guest computer (Debian). Used by the Docker runtime directly, and by the
# Firecracker runtime as the source of the microVM root filesystem.
FROM debian:bookworm-slim
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
      xvfb chromium imagemagick xdotool ca-certificates fonts-liberation \
      procps git curl python3 libnss3-tools e2fsprogs \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -u 1000 -s /bin/bash agent \
    && useradd -m -u 1001 -s /usr/sbin/nologin browser \
    && chmod 0700 /home/browser \
    && mkdir -p /home/agent/workspace /home/agent/browser \
    && chown -R agent:agent /home/agent
COPY nomi-guestd /usr/local/bin/nomi-guestd
COPY nomi-egress /usr/local/bin/nomi-egress
ENV HOME=/home/agent
WORKDIR /home/agent/workspace
ENTRYPOINT ["/usr/local/bin/nomi-guestd", "serve"]
