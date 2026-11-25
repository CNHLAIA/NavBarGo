# 按视图读取收藏并增量保存
## Why

打开首页和拖动单张卡片的等待时间会随无关收藏增长。SQLite 单行快照、HTTP 整库往返和前端整页重绘共同放大了操作成本。

## What Changes

- 按首页、目录、未归类、全部和搜索读取，提供分页、目录计数与独立图标。
- 按操作提交单项或批量变更，沿用 revision 并在事务中确认，页面即时显示移动位置并处理失败。
- 将旧 SQLite 快照事务性迁移到按行存储，保留书签身份、顺序、授权和导入导出。
- 局部更新侧栏、卡片和选择状态，实测请求大小及首屏、拖动反馈和持久化耗时。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

- `bookmark-start-page` 规定首页、深链接、分页搜索和局部交互的读取边界。
- `bookmark-library` 规定增量写入、跨页选择、升级完整性和失败恢复。
- `bookmark-transfer` 规定局部加载时导入和导出的完整范围。

## Impact

涉及 Go 收藏存储与 HTTP、Web API 和视图、扩展目录查询及 SQLite 升级。保留已有备份和完整导出入口。
