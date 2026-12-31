# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
ARG REGISTRY_CHAINGUARD=cgr.dev
ARG REGISTRY_GHCR=ghcr.io
ARG GOOSE_VERSION=1.64.0
ARG GOOSE_SHA256_AMD64=b5e60faa5ba4a90d146ecd2dd49d10a4d87155a0ef87bf12e0069ddae095e5f2
ARG GOOSE_SHA256_ARM64=be89e888a0bdf0ec098246b33a3ba35acc5dc96b09b78f109340d1f1796e0775

FROM ${REGISTRY_GHCR}/astral-sh/uv:0.14.0@sha256:63f073253f2826c7776cfd6072c08003422c4ada0ed87c7edc734ad2358f2c7f AS uv

FROM ${REGISTRY_CHAINGUARD}/chainguard/wolfi-base:latest@sha256:74d536b01031e1db25591bbad60e580f3cd971931b0137514156327da6b1ab3b AS node
RUN printf 'https://packages.wolfi.dev/os\n' > /etc/apk/repositories \
 && apk add --no-cache nodejs-26 npm
COPY ops/docker/agent-runner/tools/moon/package.json ops/docker/agent-runner/tools/moon/package-lock.json /opt/moon/
COPY ops/docker/agent-runner/tools/openspec/package.json ops/docker/agent-runner/tools/openspec/package-lock.json /opt/openspec/
COPY ops/docker/agent-runner/tools/qwen-code/package.json ops/docker/agent-runner/tools/qwen-code/package-lock.json /opt/qwen-code/
COPY ops/docker/agent-runner/tools/pi/package.json ops/docker/agent-runner/tools/pi/package-lock.json /opt/pi/
COPY ops/docker/agent-runner/tools/codex/package.json ops/docker/agent-runner/tools/codex/package-lock.json /opt/codex/
COPY ops/docker/agent-runner/tools/opencode/package.json ops/docker/agent-runner/tools/opencode/package-lock.json /opt/opencode/
RUN for tool in moon openspec qwen-code opencode pi codex; do \
      npm ci --prefix "/opt/${tool}" --omit=dev --no-audit --no-fund || exit 1; \
    done \
 && (cd /opt/opencode/node_modules/@opencode/cli && node postinstall.mjs) \
 && rm -rf /opt/qwen-code/node_modules/@lydell /opt/qwen-code/node_modules/@qwen-code/qwen-code/node_modules/@lydell \
 && rm -rf /opt/codex/node_modules/@openai/codex-linux-*/vendor/*/codex-resources/voice

FROM scratch AS goose-archives
ARG GOOSE_VERSION
ARG GOOSE_SHA256_AMD64
ARG GOOSE_SHA256_ARM64
ADD --checksum=sha256:${GOOSE_SHA256_AMD64} https://github.com/aaif-goose/goose/releases/download/v${GOOSE_VERSION}/goose-x86_64-unknown-linux-musl.tar.gz /amd64.tar.gz
ADD --checksum=sha256:${GOOSE_SHA256_ARM64} https://github.com/aaif-goose/goose/releases/download/v${GOOSE_VERSION}/goose-aarch64-unknown-linux-musl.tar.gz /arm64.tar.gz

FROM ${REGISTRY_CHAINGUARD}/chainguard/wolfi-base:latest@sha256:74d536b01031e1db25591bbad60e580f3cd971931b0137514156327da6b1ab3b

ARG TARGETARCH
ARG IMAGE_CREATED=1970-01-01T00:00:00Z
ARG IMAGE_VERSION=0.0.0-dev
ARG IMAGE_REVISION=unknown
ARG GOOSE_VERSION
ARG OPENHANDS_VERSION=1.16.0
# renovate: datasource=pypi depName=pyyaml
ARG PYYAML_VERSION=6.0.5

ENV PYTHONUNBUFFERED=1 \
    OPENHANDS_SUPPRESS_BANNER=1 \
    PYTHONWARNINGS=ignore::DeprecationWarning \
    UV_TOOL_BIN_DIR=/usr/local/bin \
    UV_TOOL_DIR=/opt/uv/tools \
    UV_PYTHON=python3.12 \
    UV_PYTHON_DOWNLOADS=never \
    UV_NO_CACHE=1

RUN printf 'https://packages.wolfi.dev/os\n' > /etc/apk/repositories \
 && sed -i 's/[<>=~].*//' /etc/apk/world \
 && apk upgrade --no-cache \
 && apk add --no-cache bash ca-certificates-bundle curl git grep jq nodejs-26 python-3.12 python-3.14-base ripgrep \
 && install -d /usr/local/bin \
 && ln -sf /usr/bin/python3.12 /usr/local/bin/python3 \
 && python3 --version && node --version | grep "^v26\." && curl --version && jq --version \
 && grep -rq --include=repositories wolfi /etc/apk \
 && ! busybox --list | grep -qx httpd

COPY --from=uv /uv /uvx /usr/local/bin/
COPY ops/docker/agent-runner/openhands-${OPENHANDS_VERSION}.constraints.txt /tmp/openhands.constraints.txt
COPY ops/docker/agent-runner/openhands-overrides.txt /tmp/openhands.overrides.txt
RUN uv tool install "openhands==${OPENHANDS_VERSION}" --constraints /tmp/openhands.constraints.txt --overrides /tmp/openhands.overrides.txt \
 && rm /tmp/openhands.constraints.txt /tmp/openhands.overrides.txt \
 && openhands --version \
 && /opt/uv/tools/openhands/bin/python -c "import os, shutil; os.setgid(1000); os.setuid(1000); assert shutil.which('openhands'), 'openhands is not executable as uid 1000, the restricted Pod Security Standard user Ploeg runs harnesses as'" \
 && /opt/uv/tools/openhands/bin/python -c "import inspect, lmnr; assert 'rollout_entrypoint' in str(inspect.signature(lmnr.observe)), 'lmnr.observe lacks rollout_entrypoint, which openhands-sdk tracing passes'"

RUN AGENT_STORE="$(find /opt/uv/tools/openhands -name agent_store.py -path '*/openhands_cli/*')" \
 && test -n "${AGENT_STORE}" \
 && grep -q 'load_public_skills=True' "${AGENT_STORE}" \
 && sed -i 's/load_public_skills=True/load_public_skills=False/' "${AGENT_STORE}" \
 && grep -q 'load_public_skills=False' "${AGENT_STORE}" \
 && ! grep -q 'load_public_skills=True' "${AGENT_STORE}" \
 && openhands --version | head -1 > /etc/openhands-version \
 && test -s /etc/openhands-version

RUN MODEL_FEATURES="$(find /opt/uv/tools/openhands -name model_features.py -path '*/openhands/sdk/llm/utils/*')" \
 && test -n "${MODEL_FEATURES}" \
 && grep -q '^SEND_REASONING_CONTENT_MODELS: list\[str\] = \[$' "${MODEL_FEATURES}" \
 && sed -i 's/^SEND_REASONING_CONTENT_MODELS: list\[str\] = \[$/& "qwen3.6", "qwen3.7", "qwen3.8", "qwen4",/' "${MODEL_FEATURES}" \
 && /opt/uv/tools/openhands/bin/python -c "from openhands.sdk.llm import Message, TextContent; from openhands.sdk.llm.utils.model_features import get_features; sent = lambda model: Message(role='assistant', content=[TextContent(text='ok')], reasoning_content='kept').to_chat_dict(cache_enabled=False, vision_enabled=False, function_calling_enabled=True, force_string_serializer=False, send_reasoning_content=get_features(model).send_reasoning_content).get('reasoning_content'); assert sent('litellm_proxy/qwen3.8-27b') == 'kept', 'OpenHands drops the reasoning of Qwen 3.8 between steps'; assert sent('qwen4-35b-a3b') == 'kept', 'OpenHands drops the reasoning of Qwen 4 between steps'; assert sent('litellm_proxy/qwen3-32b') is None, 'OpenHands sends the reasoning of a Qwen that does not keep it'"

ENV LITELLM_LOCAL_MODEL_COST_MAP=True

COPY --chmod=0755 ops/docker/agent-runner/openhands-terminal-description.sh /tmp/
RUN /tmp/openhands-terminal-description.sh /opt/uv/tools/openhands

COPY ops/docker/agent-runner/tools/openhands-agent-server /opt/openhands-agent-server
RUN uv sync --project /opt/openhands-agent-server --frozen --no-dev --compile-bytecode \
 && /tmp/openhands-terminal-description.sh /opt/openhands-agent-server/.venv \
 && rm /tmp/openhands-terminal-description.sh \
 && ln -s /opt/openhands-agent-server/.venv/bin/agent-server /usr/local/bin/agent-server \
 && HOME=/tmp /opt/openhands-agent-server/.venv/bin/python -c "import os, shutil; os.setgid(1000); os.setuid(1000); assert shutil.which('agent-server'), 'agent-server is not executable as uid 1000'; import openhands.agent_server.api, openhands.tools.terminal"

COPY ops/docker/agent-runner/tools/hermes /tmp/hermes
RUN /tmp/hermes/install.sh /opt/hermes \
 && ln -s /opt/hermes/bin/ploeg-hermes-acp /usr/local/bin/ploeg-hermes-acp \
 && HERMES_HOME=/tmp/hermes-home HOME=/tmp /opt/hermes/.venv/bin/python -c "import os, shutil; os.setgid(1000); os.setuid(1000); assert shutil.which('ploeg-hermes-acp'), 'ploeg-hermes-acp is not executable as uid 1000'; import run_agent, acp_adapter.server" \
 && rm -rf /tmp/hermes /tmp/hermes-home

COPY --from=node /opt/moon /opt/moon
COPY --from=node /opt/openspec /opt/openspec
RUN ln -s /opt/moon/node_modules/.bin/moon /usr/local/bin/moon \
 && ln -s /opt/moon/node_modules/.bin/moonx /usr/local/bin/moonx \
 && ln -s /opt/openspec/node_modules/.bin/openspec /usr/local/bin/openspec \
 && moon --version && moonx --help >/dev/null && openspec --version

ENV OPENSPEC_TELEMETRY=0 \
    DO_NOT_TRACK=1 \
    QWEN_USAGE_STATISTICS_ENABLED=false \
    GOOSE_TELEMETRY_OFF=1

COPY --from=node /opt/qwen-code /opt/qwen-code
RUN ln -s /opt/qwen-code/node_modules/.bin/qwen /usr/local/bin/qwen \
 && cd /opt/qwen-code/node_modules/@qwen-code/qwen-code \
 && node --input-type=module -e 'for (const m of ["@lydell/node-pty", "node-pty"]) { if (await import(m).then(() => true, () => false)) { console.error(`${m} still resolves; Qwen Code runs its shell without a PTY in this image`); process.exit(1); } }' \
 && test "$(qwen --version)" = "$(node -p 'require("/opt/qwen-code/package.json").dependencies["@qwen-code/qwen-code"]')"

COPY --from=node /opt/opencode /opt/opencode
RUN ln -s /opt/opencode/node_modules/.bin/opencode /usr/local/bin/opencode \
 && test "$(opencode --version)" = "opencode v$(node -p 'require("/opt/opencode/package.json").dependencies["@opencode/cli"]')" \
 && opencode acp --help >/dev/null \
 && rg --version

COPY --from=node /opt/pi /opt/pi
RUN ln -s /opt/pi/node_modules/.bin/pi /usr/local/bin/pi \
 && ln -s /opt/pi/node_modules/.bin/pi-acp /usr/local/bin/pi-acp \
 && test "$(PI_OFFLINE=1 HOME=/tmp pi --version)" = "$(node -p 'require("/opt/pi/package.json").dependencies["@earendil-works/pi-coding-agent"]')" \
 && rm -rf /tmp/.pi

COPY --from=node /opt/codex /opt/codex
RUN ln -s /opt/codex/node_modules/.bin/codex-acp /usr/local/bin/codex-acp \
 && codex-acp --version | grep -F "$(node -p 'require("/opt/codex/package.json").dependencies["@agentclientprotocol/codex-acp"]')" \
 && /opt/codex/node_modules/.bin/codex --version

RUN --mount=type=bind,from=goose-archives,target=/tmp/goose \
    tar -xzf "/tmp/goose/${TARGETARCH}.tar.gz" -C /usr/local/bin ./goose \
 && chown 0:0 /usr/local/bin/goose \
 && chmod 0755 /usr/local/bin/goose \
 && goose --version | grep -F "${GOOSE_VERSION}"

RUN uv pip install --system --break-system-packages --no-deps "pyyaml==${PYYAML_VERSION}" \
 && python3 -c "import yaml; print('pyyaml', yaml.__version__)"

COPY LICENSE NOTICE /usr/share/doc/ploeg/
COPY --chmod=0755 ops/docker/agent-runner/litellm-key.mjs /usr/local/bin/litellm-key
COPY --chmod=0755 ops/docker/agent-runner/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN if litellm-key mint 2>/dev/null; then echo "litellm-key mint succeeded with no configuration" >&2; exit 1; fi

WORKDIR /workspace

LABEL org.opencontainers.image.title="agent-runner" \
      org.opencontainers.image.description="Ploeg agent image: the OpenHands, OpenCode, Qwen Code, goose, Pi and Codex harnesses with git, moon and openspec" \
      org.opencontainers.image.source="https://github.com/ploeg-hq/ploeg" \
      org.opencontainers.image.url="https://github.com/ploeg-hq/ploeg" \
      org.opencontainers.image.documentation="https://github.com/ploeg-hq/ploeg/blob/development/ops/docker/agent-runner/README.md" \
      org.opencontainers.image.vendor="Ploeg contributors" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.created="${IMAGE_CREATED}" \
      org.opencontainers.image.version="${IMAGE_VERSION}" \
      org.opencontainers.image.revision="${IMAGE_REVISION}"

ENTRYPOINT ["docker-entrypoint.sh"]
