ARG REGISTRY_CHAINGUARD=cgr.dev

FROM ${REGISTRY_CHAINGUARD}/chainguard/wolfi-base:latest@sha256:74d536b01031e1db25591bbad60e580f3cd971931b0137514156327da6b1ab3b

RUN printf 'https://packages.wolfi.dev/os\n' > /etc/apk/repositories \
 && sed -i 's/[<>=~].*//' /etc/apk/world \
 && apk upgrade --no-cache \
 && apk add --no-cache bash ca-certificates-bundle coreutils curl gawk git gpgv grep jq openssh-client py3.12-pyyaml python-3.12 sed \
 && install -d /usr/local/bin \
 && ln -sf /usr/bin/python3.12 /usr/local/bin/python3 \
 && echo '{}' | python3 -m json.tool && python3 -c "import yaml" \
 && ! busybox --list | grep -qx httpd
RUN git config --system user.name "Claude" \
 && git config --system user.email "noreply@anthropic.com" \
 && git config --system --add safe.directory '*'

COPY LICENSE NOTICE /usr/share/doc/ploeg/
COPY ops/claude-runner/claude-code.env /opt/ploeg/claude-runner/claude-code.env
COPY --chmod=0755 ops/claude-runner/install-claude-code /usr/local/bin/ploeg-install-claude-code
COPY --chmod=0755 ops/claude-runner/claude /usr/local/bin/claude
COPY --chmod=0755 ops/claude-runner/checkout ops/claude-runner/post-session /opt/ploeg/claude-runner/hooks/
COPY --chmod=0755 ops/claude-runner/spawn-runner /opt/ploeg/claude-runner/orchestrator-hooks/
COPY --chmod=0755 ops/claude-runner/runner-from-work-order /usr/local/bin/ploeg-claude-runner-from-work-order
RUN adduser -D -u 1000 -s /bin/bash runner \
 && install -d -m 0755 /opt/claude-code
COPY --chown=runner:runner ops/claude-runner/claude-home/ /home/runner/.claude/
RUN chmod 0755 /home/runner/.claude/hooks/save-final-message

USER runner
WORKDIR /home/runner
ENTRYPOINT ["claude"]
