FROM python:3.11-slim-bookworm
LABEL maintainer="Opensource @ CYBERTEC <cpo-community@googlegroups.com>"

EXPOSE 8081

COPY requirements.txt /
COPY start_server.sh /

# the compiler and headers are needed for packages without a binary wheel only
RUN apt-get update \
    && apt-get install --no-install-recommends -y autoconf automake build-essential libtool \
    && pip install --no-cache-dir -r /requirements.txt \
    && apt-get purge -y --auto-remove autoconf automake build-essential libtool \
    && rm -rf /var/lib/apt/lists/*

COPY operator_ui /operator_ui

ARG VERSION=dev
RUN sed -i "s/__version__ = .*/__version__ = '${VERSION}'/" /operator_ui/__init__.py

WORKDIR /
CMD ["/usr/local/bin/python3", "-m", "operator_ui"]
