FROM ubuntu:26.04

ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        build-essential ca-certificates debhelper dpkg-dev golang-go lintian \
    && rm -rf /var/lib/apt/lists/*
