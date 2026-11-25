# 快速开始

安装 Docker 和 Compose，下载源码，在项目根目录打开终端。

Windows PowerShell 7 可用 `New-Item -ItemType Directory -Path data -Force` 创建目录。macOS 可运行 `mkdir -p data`。原生 Linux 首次创建时让 UID 和 GID `10001` 拥有该目录，例如 `sudo install -d -m 0700 -o 10001 -g 10001 ./data`。

在仓库根目录运行：

```sh
docker build -t navbargo:local .
docker compose up -d --no-build --wait
```

初始化所有者账号，密码至少 11 个字符。程序从标准输入读取密码。

```powershell
$ownerPassword = Read-Host 'NavBarGo 所有者密码' -MaskInput
$ownerPassword | docker compose exec -T navbargo navbargo owner owner
Remove-Variable ownerPassword
```

```bash
read -rs -p 'NavBarGo 所有者密码: ' ownerPassword
printf '%s\n' "$ownerPassword" | docker compose exec -T navbargo navbargo owner owner
unset ownerPassword
```

打开 `http://localhost:8080` 并登录。用同一命令重置所有者凭据会撤销已有会话和扩展授权。另一个浏览器登录相同服务后可以访问同一份收藏。
