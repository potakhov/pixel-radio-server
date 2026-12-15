# The music intake: PowerShell 7, ffmpeg, TagLibSharp, the pipeline, the skill and the runner. Built for amd64 and arm64.
#
# Claude Code is not in the image: the runner installs it on first start into the data volume (/data/home), with
# Anthropic's installer, and updates it there (CLAUDE_CODE_VERSION). Each user brings their own key or token.
FROM debian:trixie-slim

ARG TARGETARCH
# PowerShell 7.6 LTS, from its GitHub release (the hashes are the release's own).
ARG PWSH_VERSION=7.6.11
ARG PWSH_SHA256_AMD64=8c0150127a24e1d2058b725d205fde9c64217934f9ff7bb1b5e14ccc68a2d798
ARG PWSH_SHA256_ARM64=92e565d57588b625d3f086b94101bc5b1250cc22d07f50b02b1f7313fee7ebb0
# TagLibSharp (LGPL-2.1), from NuGet; the hash is the DLL's.
ARG TAGLIB_VERSION=2.3.0
ARG TAGLIB_SHA256=dad93b152d55cf6a58b2037bcf9dd34b45d87761fe5ed61a232b3d4641d2a5d3

# bash, curl: Claude Code's installer. ffmpeg: conversion and art. python3: the runner. tini: reaps the agent's children.
# The rest is for the agent's own checks (file, jq, unzip, less, procps).
RUN apt-get update \
 && apt-get install -y --no-install-recommends bash ca-certificates curl ffmpeg python3 tini libicu76 \
      file jq unzip less procps \
 && rm -rf /var/lib/apt/lists/*

RUN case "$TARGETARCH" in \
      amd64) arch=x64;   sum=$PWSH_SHA256_AMD64 ;; \
      arm64) arch=arm64; sum=$PWSH_SHA256_ARM64 ;; \
      *) echo "unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac \
 && curl -fsSL -o /tmp/pwsh.tgz "https://github.com/PowerShell/PowerShell/releases/download/v$PWSH_VERSION/powershell-$PWSH_VERSION-linux-$arch.tar.gz" \
 && echo "$sum  /tmp/pwsh.tgz" | sha256sum -c - \
 && mkdir -p /opt/microsoft/powershell \
 && tar -xzf /tmp/pwsh.tgz -C /opt/microsoft/powershell \
 && chmod +x /opt/microsoft/powershell/pwsh \
 && ln -s /opt/microsoft/powershell/pwsh /usr/local/bin/pwsh \
 && rm /tmp/pwsh.tgz

COPY scripts /app/scripts
RUN curl -fsSL -o /tmp/taglib.nupkg "https://www.nuget.org/api/v2/package/TagLibSharp/$TAGLIB_VERSION" \
 && unzip -p /tmp/taglib.nupkg lib/netstandard2.0/TagLibSharp.dll >/app/scripts/lib/TagLibSharp.dll \
 && echo "$TAGLIB_SHA256  /app/scripts/lib/TagLibSharp.dll" | sha256sum -c - \
 && rm /tmp/taglib.nupkg
COPY skill /app/skill
COPY runner /app/runner
COPY entrypoint.sh /usr/local/bin/entrypoint
RUN chmod +x /usr/local/bin/entrypoint /app/runner/*.py \
 && ln -s /app/runner/intake.py /usr/local/bin/intake \
 && mkdir -p /data /music /inbox && chmod 1777 /data

ENV PYTHONUNBUFFERED=1 POWERSHELL_TELEMETRY_OPTOUT=1 POWERSHELL_UPDATECHECK=Off DOTNET_NOLOGO=1 \
    DISABLE_AUTOUPDATER=1 HOME=/data/home PATH=/data/home/.local/bin:$PATH \
    INTAKE_DATA=/data MUSIC_LIBRARY=/music INTAKE_INBOX=/inbox \
    INTAKE_SCRIPTS=/app/scripts INTAKE_SKILL=/app/skill/process-intake \
    PUID=1000 PGID=1000
EXPOSE 8090
HEALTHCHECK --interval=1m --timeout=10s --start-period=10m CMD ["intake", "health"]
ENTRYPOINT ["tini", "--", "/usr/local/bin/entrypoint"]
CMD ["intake", "serve"]
