FROM golang:1.25-alpine AS build
# 构建期出网（go mod download）需要代理/镜像源时，用 --build-arg 传入：
#   GOPROXY / HTTP_PROXY / HTTPS_PROXY / NO_PROXY（未设置则走默认直连）
ARG GOPROXY
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ENV GOPROXY=${GOPROXY:-https://proxy.golang.org,direct}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/oidc-deploy ./cmd/oidc-deploy

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/oidc-deploy /usr/local/bin/oidc-deploy
ENV CONFIG=/app/deploy.yml \
    LISTEN=127.0.0.1:9105 \
    TZ=Asia/Shanghai
EXPOSE 9105
ENTRYPOINT ["oidc-deploy"]
