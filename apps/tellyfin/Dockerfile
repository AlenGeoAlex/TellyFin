# TellyFin: one static Go binary, plus Python with guessit for the name parser.
#   docker build -t alenalex/tellyfin apps/tellyfin

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
# modernc's SQLite is pure Go, so the binary needs no C library.
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /tellyfin ./cmd/tellyfin

FROM python:3.12-slim
# guessit is pinned: parser.py's rules and the name tests are checked against this version.
RUN pip install --no-cache-dir guessit==4.5.5
COPY --from=build /tellyfin /usr/local/bin/tellyfin
ENV DATA_DIR=/data \
    PARSER_PYTHON=python3 \
    LOG_FORMAT=json
VOLUME /data
# Runs as root, like the TypeScript bot, so files in the library keep their owner.
ENTRYPOINT ["tellyfin"]
CMD ["run"]
