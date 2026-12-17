# Linux reference environment for the conformance suite. It provides GNU
# coreutils, sed, grep and findutils plus ripgrep, tree and Git, so the
# suite compares AgentFS against the same tools in CI and on developer
# machines. Hosted runner images can change their utilities (Ubuntu 26.04
# ships uutils coreutils), so the base image is pinned by digest.
# Use the mirror to avoid Docker Hub rate limits on shared CI runners.
FROM mirror.gcr.io/library/golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28

RUN apt-get update \
	&& apt-get install --yes --no-install-recommends ripgrep=14.1.1-1+b4 tree=2.2.1-1 \
	&& rm -rf /var/lib/apt/lists/*

# Fetch the checked-in Go modules during the image build so the test run can
# keep networking disabled and mount the checkout read-only.
ENV GOMODCACHE=/opt/agentfs-go-mod
COPY go.mod go.sum /tmp/agentfs-module/
RUN cd /tmp/agentfs-module && go mod download && rm -rf /tmp/agentfs-module

# Run as an unprivileged user so permission cases behave as they do for
# developers. UID 1001 matches the GitHub-hosted runner's checkout owner.
RUN useradd --create-home --uid 1001 tester
USER tester
ENV GOFLAGS=-buildvcs=false
