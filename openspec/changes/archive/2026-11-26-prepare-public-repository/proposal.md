# Proposal

## Why

NavBarGo 准备公开源码。首次访问的人需要先看懂它能做什么，而当前 README 和早期提交同时记录了维护者的部署环境。仓库里的扩展也默认信任该实例。

## What Changes

- 删除原有产品参考稿和个人书签导出。根 README 用一段介绍和简短索引引导读者，操作步骤拆到 docs。
- 把部署、测试、扩展清单和历史规格中的实例信息换成通用配置或虚构数据。扩展提供通用包，自托管者也可以为自己的 HTTPS 实例构建一键授权包。
- **BREAKING**：本地发布分支由 `master` 更名为 `main`。重建受影响的提交及其后代，保留原有按功能分批的组织和作者公开邮箱。
- 根据个人导出文件的 Git 对象精确删除六个本地检查点。通过独立本地克隆检查将来会公开的完整历史。

## Capabilities

### New Capabilities

### Modified Capabilities

- `bookmark-library` 增加扩展分发要求，定义通用包的手动授权，以及面向指定实例构建时的一键授权范围。

## Impact

涉及 README、docs、部署样例、测试、OpenSpec 归档、扩展与其 Go 和 Docker 打包入口，以及本地 Git 引用和历史。交付物是验收过的本地发布分支。
