# EZCipherProxy

EZCipherProxy 是基于 Go 和 Gin 的 API 代理，兼容 [EZ_THEME](https://github.com/EZTHEME/EZ_THEME) 的路径加密协议。解密请求路径后转发到 Xboard，支持订阅路径、支付回调、访问限流和并发限制。

## 快速开始

复制配置模板并填写后端地址及与 EZ_THEME 一致的密钥。

```bash
cp .env.example .env
```

已有 `.env` 时请保留原文件。配置值后不要添加行内注释。系统环境变量优先于 `.env`。

本地运行需要 Go 1.24 或以上版本。

```bash
go run .
```

## 配置

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `PORT` | `3000` | 监听端口 |
| `BACKEND_API_URL` | 必填 | HTTP(S) 后端根地址，可包含基础路径 |
| `AES_KEY` | 必填 | 16 字节 UTF-8 字符串，与 EZ_THEME 一致 |
| `PATH_PREFIX` | 空 | 外部请求前缀，例如 `/ez` |
| `API_PREFIX` | `/api/v1` | 普通 API 转发前缀 |
| `ALLOWED_PAYMENT_NOTIFY_PATHS` | 空 | 支付回调直通路径，多个路径用英文逗号分隔 |
| `CORS_ORIGIN` | `*` | `*` 允许所有来源且不启用凭据，其他值启用白名单 |
| `ALLOWED_ORIGINS` | `*` | 白名单模式下填写完整来源，多个来源用英文逗号分隔 |
| `REQUEST_TIMEOUT` | `30000` | 转发总超时，单位为毫秒 |
| `MAX_IDLE_CONNS` | `100` | 连接池空闲连接上限，同时用于每个主机 |
| `IDLE_CONN_TIMEOUT` | `90s` | 空闲连接保留时间 |
| `ENABLE_LOGGING` | `false` | 记录请求状态和耗时 |
| `DEBUG_MODE` | `false` | 开启 Gin 调试模式 |

密钥和 IV 按字符串原始字节使用，不进行十六进制解码或大小写转换。现有 CBC 协议不提供密文完整性认证，升级加密协议需要客户端同步适配。

如需跨域携带凭据，设置 `CORS_ORIGIN=restricted`，并将 `ALLOWED_ORIGINS` 设置为实际来源，例如 `https://app.example.com`。

## 转发规则

- 解密为 `/user/info` 时，转发到 `/api/v1/user/info`。
- 解密路径匹配订阅路径前缀时，校验令牌段并直接转发。
- 配置的订阅路径也支持明文 GET/HEAD 访问，例如 `/你的私有订阅前缀/令牌`，供不支持自定义 `X-IV` 请求头的订阅客户端使用。该路径只允许一个 16–128 位 URL 安全字符令牌段，并应用相同的限流和并发限制；无效地址返回本项目订阅错误码，不转发上游错误内容。
- `ALLOWED_PAYMENT_NOTIFY_PATHS` 中的完整支付回调路径会在 `PATH_PREFIX` 检查前做精确匹配，命中后直接转发并保留查询参数；支付回调路由下未命中的路径返回 `PAYMENT_NOTIFY_INVALID`，不会进入普通代理。配置路径不包含外部 `PATH_PREFIX` 或查询参数。
- 设置 `PATH_PREFIX=/ez` 后，外部请求需带 `/ez` 前缀。
- `/healthz` 和 `/readyz` 提供健康检查，无需加密。

以上路径示例使用默认 API 和订阅前缀。流式响应也受请求总超时限制。

## 访问频率限制

通过 Go 官方 `golang.org/x/time/rate` 令牌桶限制普通请求。默认关闭，开启示例

```env
ENABLE_RATE_LIMIT=true
RATE_LIMIT_PER_SECOND=10
RATE_LIMIT_BURST=20
```

每个 IP 每秒补充 10 个令牌，最多积累 20 个。超限返回 429 和 `Retry-After`。

限流使用直连 IP，不信任 `X-Forwarded-For`。经过反向代理时，代理后的用户共享限额。限额仅在当前进程内生效。

## 并发限制

通过 Go 官方 `golang.org/x/sync/semaphore` 控制同时转发的普通请求数。默认关闭，开启示例

```env
ENABLE_CONCURRENCY_LIMIT=true
MAX_CONCURRENT_REQUESTS=100
```

达到上限立即返回 503 和 `Retry-After`。请求结束后释放名额，流式响应在结束前持续占用名额。

两种限制可独立启用。支付回调和健康检查不受这两项限制。

## Docker 部署

使用项目中的 Compose 配置

```bash
docker compose up -d --build
docker compose logs -f middleware
```

使用 GHCR 镜像

```bash
docker run -d --name ezcipherproxy --restart unless-stopped \
  --env-file .env -p 3000:3000 ghcr.io/imrelax/ezcipherproxy:latest
```

端口映射需与 `PORT` 一致。私有镜像需要先登录 GHCR。

## 测试与构建

```bash
go test ./...
go test -race ./...
go vet ./...
```

运行 `./build.sh` 可生成 Linux AMD64、ARM64 程序及配置模板，输出到 `dist/`。

GitHub Actions 在 main 分支更新、推送 v 开头的标签或手动触发时运行测试、Vet 和 govulncheck。只有推送 v 开头的标签，或手动触发时勾选 release 输入，才会构建并发布 AMD64、ARM64 镜像到 GHCR 并创建 GitHub Release；普通提交不发布。

请勿提交真实的 `.env` 文件或密钥。

## 请求大小与订阅路径保护

`MAX_REQUEST_BODY_BYTES=8388608` 限制请求体大小，单位为字节。

通过 `SUBSCRIPTION_ALLOWED_PATHS` 设置后端订阅路径前缀，多个前缀使用英文逗号分隔。请在部署环境中配置自己的私有前缀，不要将真实前缀提交到仓库。程序要求前缀后有且仅有一个 16–128 位 URL 安全字符令牌段，并由后端验证令牌是否有效。留空时不允许订阅转发。格式不合法或上游判定令牌无效时统一返回 `SUBSCRIPTION_INVALID`，不会公开上游错误正文或响应头。

订阅请求的上游 HTTP 错误会转换为本项目 JSON 错误，包含 `code` 和 `message`，不转发上游错误正文或响应头。401、403、404、410 对应 `SUBSCRIPTION_INVALID`，429 对应 `SUBSCRIPTION_RATE_LIMITED`，5xx 对应 `SUBSCRIPTION_UNAVAILABLE`，其余 4xx 对应 `SUBSCRIPTION_REQUEST_INVALID`。

GitHub Actions 使用 Go 1.27 运行测试、Vet 和 govulncheck。Docker 构建使用 Go 1.27。

## 版本号

启动日志包含 `version=`。运行 `./proxy-server --version` 可查看版本。
本地默认版本为 `dev`，可使用 `VERSION=v0.0.5 ./build.sh` 指定版本。
GitHub Actions 使用版本标签作为程序版本，普通提交使用 `dev-提交号`。
