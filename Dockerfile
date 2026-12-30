FROM golang:1.27-alpine AS builder
WORKDIR /app
RUN apk add --no-cache git
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o main ./cmd/payment-service


FROM gcr.io/distroless/static-debian13:nonroot
WORKDIR /app
COPY --from=builder /app/main .
USER nonroot
EXPOSE 8081
ENTRYPOINT ["/app/main"]
