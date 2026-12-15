# syntax=docker/dockerfile:1
# The recorder of the docs' clips: vhs (charmbracelet), which runs a shell in a terminal of its own, draws each
# frame itself and writes the GIF with ffmpeg, plus the kubectl, helm and vim the clip types, gifsicle, which
# appends the Slack still, and the CA certificates helm needs to pull the chart from ghcr.io (the base has none
# since vhs 2 dropped Chromium, whose dependencies brought them). The base is pinned by digest and the two
# binaries by version and SHA-256; vim, gifsicle and ca-certificates come unpinned from the base's Debian release,
# so they can differ between builds. record.sh builds it as agent-kourier-clip-vhs:dev; nothing pushes it.
#
# kubectl matches the kind node of hack/kind/lib.sh (NODE_IMAGE), and helm is the version CI pins
# (.github/workflows/ci.yml, azure/setup-helm). Renovate does not see these URLs: bump them by hand with those two.

FROM ghcr.io/charmbracelet/vhs:v2.0.0@sha256:7aeb3b71e4bb872e0177b6945a622c252ee9ced46b7a0007ede1b96c557799ca AS base
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates vim gifsicle \
 && rm -rf /var/lib/apt/lists/*

FROM base AS tools-amd64
ADD --checksum=sha256:6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f \
    https://dl.k8s.io/release/v1.37.0/bin/linux/amd64/kubectl /usr/local/bin/kubectl
ADD --checksum=sha256:d1c0278d46beab79582d7e50f5b3dc206944ba8e577cde618513fd07daa53983 \
    https://get.helm.sh/helm-v4.3.2-linux-amd64.tar.gz /tmp/helm.tar.gz

FROM base AS tools-arm64
ADD --checksum=sha256:922df28df248cc00a9e025f947704f1d1482de64ece54cfe57e61f19eaf1eef3 \
    https://dl.k8s.io/release/v1.37.0/bin/linux/arm64/kubectl /usr/local/bin/kubectl
ADD --checksum=sha256:df31cb61680ef728f82c770e5280dd565617bee6b039d37e85c677288be4bbb0 \
    https://get.helm.sh/helm-v4.3.2-linux-arm64.tar.gz /tmp/helm.tar.gz

FROM tools-${TARGETARCH}
RUN chmod 0755 /usr/local/bin/kubectl \
 && tar -xzf /tmp/helm.tar.gz -C /usr/local/bin --strip-components=1 --wildcards '*/helm' \
 && rm /tmp/helm.tar.gz
# Colours on, line numbers, and every match of a search highlighted, so the viewer sees the lines marked "yours".
RUN printf '%s\n' 'syntax on' 'set number' 'set hlsearch' 'set laststatus=0' 'set shortmess+=I' >/root/.vimrc
