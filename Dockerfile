# 构建阶段：容器内编译，无需手动预编译二进制
FROM golang:1.24-alpine AS build
# 默认使用国内代理拉取依赖（proxy.golang.org 在部分网络下不可达）；
# 如需官方源可构建时覆盖：docker build --build-arg GOPROXY=https://proxy.golang.org,direct .
ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o go_ddns .

# 运行阶段：配置不再打包进镜像（含 AccessKey 等敏感信息），运行时挂载
FROM alpine:latest
WORKDIR /app
COPY --from=build /src/go_ddns /app/go_ddns
EXPOSE 8080
CMD ["./go_ddns"]