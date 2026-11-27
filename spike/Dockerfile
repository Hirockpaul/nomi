FROM debian:bookworm-slim
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
    xvfb chromium imagemagick x11-apps ca-certificates fonts-liberation \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -m -s /bin/bash agent
USER agent
WORKDIR /home/agent
ENV DISPLAY=:99
CMD ["sh","-c","Xvfb :99 -screen 0 1280x800x24 & sleep 1; chromium --no-sandbox --disable-gpu --no-first-run about:blank >/dev/null 2>&1 & sleep infinity"]
