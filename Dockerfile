# 构建 Mailbucket
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o /out/mailbucket ./cmd/mail-go

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/mailbucket /app/mailbucket
COPY prod/new_index.html /app/prod/new_index.html
COPY baseline/openapi.yaml /app/baseline/openapi.yaml
USER nonroot:nonroot
EXPOSE 8090 465
ENTRYPOINT ["/app/mailbucket"]
