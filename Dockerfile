FROM golang:1.27 AS build
ENV GOTOOLCHAIN=auto
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags "-s -w" -o /out/solax-relay .
RUN mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/solax-relay /solax-relay
COPY --from=build --chown=65532:65532 /out/data /data
VOLUME /data
EXPOSE 8883 8080
ENTRYPOINT ["/solax-relay", "-db", "/data/relay.db", "-ports", "8883", "-tls-ports", "8883", "-web", "0.0.0.0:8080", "-web-auth-file", "/run/secrets/web-auth"]
