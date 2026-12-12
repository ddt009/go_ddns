# 构建阶段：容器内编译，无需手动预编译二进制
FROM golang:1.24-alpine AS build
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