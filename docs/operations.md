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

首次部署按[快速开始](getting-started.md)创建数据目录和所有者。从整库 JSON 版本升级前，使用运行中的旧版本按下节备份，并保留该镜像。新版首次打开数据库时在事务内迁移并核对顺序。需要回退时先保存升级后的数据库，再配对恢复旧镜像和升级前的备份。

## SQLite 备份与恢复

SQLite 在宿主机项目下的 `./data/navbargo.sqlite`，对应容器内的 `/data/navbargo.sqlite`。替换应用容器时沿用这个目录。下面的备份命令生成一致的 SQLite 快照，包含目录、书签、备注、图标、顺序与账号数据。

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

登录后核对目录、备注、图标和常用顺序。
