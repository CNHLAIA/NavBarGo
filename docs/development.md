# 本地开发

使用 go.mod 声明的 Go 版本和 Node.js 24。运行以下命令安装依赖、生成页面和扩展包，再执行测试。

```sh
npm ci
npm run build
go run ./cmd/pack-extension
go test ./...
node --test tests/*.test.mjs
npm run test:views
```

浏览器测试需要 Chromium。可将 `NAVBARGO_TEST_BROWSER` 指向已安装的 Chrome 或 Chromium 可执行文件。开发服务用 `go run ./cmd/navbargo serve` 启动，在 `http://localhost:8080` 访问；首次使用时将密码通过标准输入传给 `go run ./cmd/navbargo owner owner`。可用 `NAVBARGO_DATA_DIR`、`NAVBARGO_WEB_DIR`、`NAVBARGO_ADDR` 和 `NAVBARGO_PUBLIC_URL` 覆盖数据目录、静态资源目录、监听地址和访问地址。

## 为自己的实例打包扩展

默认 ZIP 位于 `dist/web/navbargo-extension.zip`，也可以直接加载源码 `extension` 目录。两种安装方式均可在扩展面板[为所选 HTTPS 实例启用一键授权](bookmarks.md)。也可在构建时绑定完整的 HTTPS 来源，让该实例直接检测到扩展。

```sh
go run ./cmd/pack-extension -pairing-origin https://nav.example.org
docker build --build-arg NAVBARGO_PAIRING_ORIGIN=https://nav.example.org -t navbargo:local .
```

两条命令分别用于本地 ZIP 和容器镜像。构建地址应与运行时的 `NAVBARGO_PUBLIC_URL` 一致，包括非默认端口。域名变更后重新构建并重新加载扩展。
