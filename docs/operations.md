# 部署、升级与备份

## 网络入口

默认只监听宿主机回环地址。将部署设置写入本地 `.env`，用自己的域名替换示例。

```dotenv
NAVBARGO_IMAGE=navbargo:local
NAVBARGO_PORT=8080
NAVBARGO_PUBLIC_URL=https://nav.example.org
```

在同一宿主机配置 HTTPS 反向代理，保留原始 Host。应用据此校验来源，HTTPS 登录使用 Secure Cookie。参见 [Caddy 示例](../deploy/Caddyfile.example)。

需要在可信局域网直接访问时，设置 `NAVBARGO_LAN_IP` 为宿主机的私网 IPv4，`NAVBARGO_LAN_URL` 为含端口的完整 HTTP 地址，并把 [局域网覆盖文件](../deploy/compose.lan.yaml) 复制为项目根目录的 `compose.override.yaml`。局域网 HTTP 登录流量未加密。不同入口分别登录，同一实例共享收藏。

## 更新和回退

在自己的构建环境给镜像打版本标签。跨主机部署时将镜像送入自己的仓库，把标签写入目标主机的 `NAVBARGO_IMAGE`，然后执行 `docker compose pull navbargo`。本地构建可直接使用本地标签。应用配置或镜像更新后运行：

```sh
docker compose up -d --no-build --wait
docker compose ps
```

首次部署按[快速开始](getting-started.md)创建数据目录和所有者。升级前使用运行中的旧版本按下节保存一致性备份，并保留旧镜像。新版首次打开数据库时会在单个事务内将空库、旧整库 JSON 或版本 1 数据库迁移到版本 2，新增图标缓存状态、缓存容量计数与最近批次记录，重复启动不会再次迁移。迁移保留原有收藏版本、目录、书签、原图标、顺序、置顶、会话和扩展授权，升级和启动本身不会触发取图。

旧版镜像会拒绝打开版本 2 数据库。需要回退时先留存升级后的数据库，再成对恢复旧镜像和升级前备份，并核对备份之后的新增或修改，避免静默丢失。

## 图标出站策略

实例仅在新增无内嵌图标的书签、编辑书签修改目标网址或图标网址且未停用也无内嵌图、所有者发起单条获取或刷新，以及预览确认全库补全时向公网取图。打开首页、浏览目录、搜索、翻页、刷新视图、读取本地图标、升级、启动、导入和打开预览均不发起外部请求。

取图优先使用已保存的图标网址（允许公网 CDN），未保存时仅请求书签站点的根路径 `/favicon.ico`，不抓取页面正文，不携带原页面路径、查询参数或片段，也不向第三方图标服务提交收藏列表。目标站点可以看到实例出口 IP 和取图时间。

出站目标只允许公网 HTTP 80 端口和 HTTPS 443 端口，拒绝带凭据的网址、无效主机名、本地域名及非公网地址。直接 IP 与 DNS 返回的全部 A 和 AAAA 记录都会归一化检查，拒绝回环、私网、链路本地、共享地址（CGNAT）、其他保留地址以及公私网混合解析结果。建立连接时固定到已校验 IP，并保留原主机名与 TLS 证书校验，防范 DNS 重绑定。内网地址不会建立连接，需要登录的公网候选可能先请求一次并在遇到认证挑战时停止，绝不使用浏览器凭据，这两类站点都可在编辑器手动上传图标。

取图禁用环境变量代理，禁止跟随 HTTP 重定向（收到重定向直接拒绝并记为跳过），不发送 Cookie、认证头、`Referer` 或系统登录信息。单次取图含 DNS 解析限时 5 秒，响应体上限 512 KiB，仅接受可解码的 PNG、JPEG、GIF 首帧、WebP 和 ICO 图片，校验单边 1024 像素限制并缩放至最长边 64 像素以内后重编码为 PNG，拒绝认证挑战、HTML、SVG 及超限或畸形内容。服务日志不记录完整网址、查询参数、图片内容或凭据，任务结果只保留脱敏后的固定中文原因分类和统计计数。

## SQLite 备份与恢复

SQLite 在宿主机项目下的 `./data/navbargo.sqlite`，对应容器内的 `/data/navbargo.sqlite`。替换应用容器时沿用这个目录。

自动缓存图标与书签原图标分开保存在同一数据库，不计入 24 MiB 收藏数据上限。单条缓存图片上限 32 KiB，实例缓存总量上限 128 MiB，写入前按替换后的总量检查，超限时保留旧图并报告容量不足。手动上传的图标经校验并重编码为 PNG 后按原内嵌格式保存，计入 24 MiB 收藏上限。

下面的备份命令生成一致的 SQLite 快照，包含目录、书签、备注、原图标、顺序、账号、会话、扩展授权，以及自动缓存图片、主动清除状态和最近批次记录。备份体积会随缓存增长，建议在备份和恢复目录预留约 2 倍于当前数据库体积的磁盘空间。两种 HTML 导出只保留原内嵌图或原图标网址，不包含自动缓存图片和主动清除状态，不能替代 SQLite 备份。

```sh
docker compose exec -T navbargo navbargo backup /data/navbargo-backup.sqlite
docker compose cp navbargo:/data/navbargo-backup.sqlite ./navbargo-backup.sqlite
```

备份命令要求输出文件名尚未存在。需要恢复时，在部署目录暂停应用，将当前 `./data` 改名留存，再把备份写到新建的 `./data/navbargo.sqlite`：

```sh
set -e
test -f ./navbargo-backup.sqlite
previous="./data-before-restore-$(date +%Y%m%d-%H%M%S)"
test ! -e "$previous"
docker compose stop navbargo
mv ./data "$previous"
install -d -m 0700 -o 10001 -g 10001 ./data
install -m 0600 -o 10001 -g 10001 ./navbargo-backup.sqlite ./data/navbargo.sqlite
docker compose up -d --no-build --wait navbargo
```

登录后核对目录、备注、原图标、已缓存图标显示、主动清除状态和常用顺序。
