FROM golang:1.27-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/admin ./cmd/admin \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/seed ./cmd/seed \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/healthcheck ./cmd/healthcheck
# Folder audio kosong: disalin ke image akhir dengan pemilik nonroot agar volume /audio bisa ditulis.
RUN mkdir -p /out/audio

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/server /out/migrate /out/admin /out/seed /out/healthcheck /app/
COPY --from=build --chown=65532:65532 /out/audio /audio
USER nonroot:nonroot
ENV AUDIO_DIR=/audio HTTP_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["/app/server"]

