package main

import (
	"log"
	"net/http"
	"os"
)

// listenAddr is the address the HTTP server binds to.
const listenAddr = ":8080"

func main() {
	// 版本号放在最前面：即使后续配置加载失败，日志里也能看到出错的版本
	log.Printf("go_ddns %s", version)

	cfg, err := loadConfig(defaultConfigFile)
	if err != nil {
		log.Fatalf("Failed to load configuration file: %v", err)
	}

	// 环境变量 BASE_PATH 可以覆盖配置文件中的 base_path
	basePath := cfg.BasePath
	if env := os.Getenv("BASE_PATH"); env != "" {
		basePath = env
	}

	srv := NewServer(defaultConfigFile, cfg, basePath, aliyunManagerFactory)

	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)

	log.Printf("Server started: http://localhost:8080%s\n", srv.BasePath())
	log.Fatal(http.ListenAndServe(listenAddr, mux))
}
