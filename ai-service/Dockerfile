FROM golang:1.23.12-alpine AS builder
RUN apk add --no-cache ca-certificates
WORKDIR /src
COPY go.mod *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-w -s" -o /uptech-ai .

FROM scratch
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /uptech-ai /uptech-ai
USER 65532:65532
EXPOSE 8000
ENTRYPOINT ["/uptech-ai"]
