FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/seed ./cmd/seed \
 && mkdir -p /media

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/ /app/
# A fresh named volume copies this directory, so the nonroot user owns it.
COPY --from=build --chown=nonroot:nonroot /media /var/lib/robot-waiter/media
# Demo data for `seed`; replace the photos in any real installation.
COPY seed /app/data
EXPOSE 8080
ENTRYPOINT ["/app/server"]
