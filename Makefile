.PHONY: build-css build-agent build-hub build run test clean

HUB_VERSION ?= v0.1.0
AGENT_VERSION ?= v0.3.0

## 使用 Tailwind CSS v4 编译前端样式到 livehub/api/web/style.css（零 node_modules 污染仓库）
build-css:
	npx -y -p tailwindcss@4 -p @tailwindcss/cli@4 sh -c 'NODE_PATH=$$(dirname $$(dirname $$(which tailwindcss))) tailwindcss -i livehub/api/tailwind.css -o livehub/api/web/style.css --minify'

## 交叉编译 linux/amd64 版 stream-agent 输出至 stream-agent/bin/stream-agent
build-agent:
	mkdir -p stream-agent/bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X yt-livehub/protocol.AgentVersion=$(AGENT_VERSION)" -o stream-agent/bin/stream-agent ./stream-agent

## 编译本机可运行的 livehub（内嵌 Web 管理页），并在根目录创建快捷软链接 hub
build-hub:
	mkdir -p livehub/bin
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X yt-livehub/protocol.HubVersion=$(HUB_VERSION)" -o livehub/bin/livehub ./livehub
	ln -sfn livehub/bin/livehub hub

## 同时构建 agent 与 hub
build: build-agent build-hub

## 直接启动控制端 livehub
run:
	go run ./livehub

## 运行全量单元测试（开启竞态检测）
test:
	go test -race -v ./...

clean:
	rm -f hub livehub/bin/livehub stream-agent/bin/stream-agent
