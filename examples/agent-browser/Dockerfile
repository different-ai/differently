FROM docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates chromium fonts-liberation python3 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --uid 10001 browser
COPY capture.py example.html /opt/agent-browser/
RUN chmod 0755 /opt/agent-browser/capture.py \
    && ln -s /opt/agent-browser/capture.py /usr/local/bin/differently-browser

USER 10001
WORKDIR /home/browser
CMD ["sleep", "infinity"]
