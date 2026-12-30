# Optional acceptance environment ONLY. No BDS download, license acceptance or game binary.
FROM ubuntu:22.04
# GTK is required only by the compiled cmd/server test harness; BDS itself is downloaded by the opt-in test.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        libayatana-appindicator3-1 \
        libcurl4 \
        libssl3 \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /acceptance \
    && chown 65534:65534 /acceptance
WORKDIR /acceptance
USER 65534:65534
# Mount NaviServer, independently built adapter package and explicitly provisioned data.
CMD ["/bin/bash"]
