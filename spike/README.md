# Milestone 0 spike

Debian + Xvfb + Chromium in Docker; screenshot via `docker exec`.

    docker build -t nomi-spike .
    docker run -d --name nomi-spike nomi-spike
    docker exec nomi-spike import -window root /tmp/shot.png
    docker cp nomi-spike:/tmp/shot.png .

Result: 1280x800 PNG captured, Chromium rendered. Chromium runs with --no-sandbox (needed in Docker; not acceptable in the microVM target).
Host: WSL2 6.6, Docker Desktop 29.6, /dev/kvm exists but is root:kvm and the user is NOT in the kvm group. Go is not installed.
