FROM python:3.12-alpine@sha256:c5ba3deef00c7758561a0f03c26f44f10589263d40e732b8748e0d1f38f6dd89 AS web
COPY web.py /opt/gallery/web.py
COPY --chmod=755 start-web /opt/gallery/start

FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS debian
RUN rm /etc/apt/sources.list.d/debian.sources && \
    printf '%s\n' 'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/20261201T000000Z bookworm main' \
    'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/20261201T000000Z bookworm-security main' \
    > /etc/apt/sources.list

FROM debian AS blender
RUN apt-get update && apt-get install -y --no-install-recommends blender && rm -rf /var/lib/apt/lists/*
COPY scene.py /opt/gallery/scene.py
# Debian’s Cycles builds can omit the optional OpenImageDenoise backend.
RUN sed -i '/^scene.cycles.use_denoising = /s/True/False/' /opt/gallery/scene.py
COPY --chmod=755 start-blender /opt/gallery/start

FROM debian AS desktop
RUN apt-get update && apt-get install -y --no-install-recommends xvfb x11vnc xauth x11-utils novnc websockify && rm -rf /var/lib/apt/lists/*
COPY viewer.html /usr/share/novnc/viewer.html
COPY --chmod=755 start-desktop /opt/gallery/desktop

FROM desktop AS doom
# Only Debian main: Freedoom data and the free Chocolate Doom engine.
RUN apt-get update && apt-get install -y --no-install-recommends freedoom chocolate-doom && rm -rf /var/lib/apt/lists/*
COPY --chmod=755 start-doom /opt/gallery/start

FROM debian AS android-app
RUN test "$(dpkg --print-architecture)" = amd64 && apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl unzip openjdk-17-jdk-headless && rm -rf /var/lib/apt/lists/*
COPY android/ /src/
RUN sh /src/build-app

FROM desktop AS android
RUN test "$(dpkg --print-architecture)" = amd64 && apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl unzip libgl1 libpulse0 libnss3 libxcomposite1 libxdamage1 libxrandr2 libxkbcommon0 libxtst6 libxcb-cursor0 libxcb-xinerama0 libxcb-xkb1 libxkbcommon-x11-0 libxi6 && rm -rf /var/lib/apt/lists/*
COPY android-sdk.lock /opt/gallery/
RUN set -eu; mkdir -p /opt/android/system-images/android-35/default; \
    while read -r digest url directory; do \
      curl -fL "$url" -o /tmp/android.zip; \
      printf '%s  %s\n' "$digest" /tmp/android.zip | sha1sum -c -; \
      unzip -q /tmp/android.zip -d "$directory"; rm /tmp/android.zip; \
    done </opt/gallery/android-sdk.lock
ENV ANDROID_HOME=/opt/android
COPY --from=android-app /gallery.apk /opt/gallery/gallery.apk
COPY --chmod=755 start-android /opt/gallery/start
