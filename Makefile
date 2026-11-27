.PHONY: build-agent build-hub build run test clean

VERSION ?= dev
LDFLAGS := -s -w -X yt-livehub/protocol.Version=$(VERSION)

## 交叉编译 linux/amd64 版 stream-agent 输出至 stream-agent/bin/stream-agent
build-agent:
	mkdir -p stream-agent/bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o stream-agent/bin/stream-agent ./stream-agent

## 编译本机可运行的 livehub（内嵌 Web 管理页）
build-hub:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o livehub-bin ./livehub

## 同时构建 agent 与 hub
build: build-agent build-hub

## 直接启动控制端 livehub
run:
	go run ./livehub

## 运行全量单元测试（开启竞态检测）
test:
	go test -race -v ./...

clean:
	rm -f livehub-bin stream-agent/bin/stream-agent
