# Blog Repairs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 消除文章覆盖与备份缺失，统一后台、CLI、MCP 行为，补足剩余审查项。

**Architecture:** store 负责原子新增、批量导入和局部更新，content 负责可逆的 Markdown 元数据，入口负责错误展示。使用现有数据库约束，不在应用启动时重写历史数据。

**Tech Stack:** Go 1.27、SQLite、net/http、html/template、MCP Go SDK。

**Spec:** [审查修复设计](../specs/2026-12-14-blog-repairs-design.md)

## Global Constraints

- 选择 B：自动别名冲突时报错，不加数字。仅显式提供合法别名的导入可以覆盖。
- 不引入新依赖，不触碰实际数据库，不丢弃、暂存或提交用户既有改动。需要重叠编辑的文件按差异分离，不能安全拆分则留工作区。
- 每项先运行新测试，确认预期失败再实现，完成后复跑该项并检查 diff。

## Review Focus

1. 同批中一篇显式、一篇自动，交换顺序也必须拒绝且不产生部分写入。
2. 同时新增同名文章，只有成功请求的正文与标签保留。
3. `_private`、`Go`、`go`、超长中文和历史别名均可无损恢复正文。
4. MCP 未传 tags 时保留，传 [] 时清空；同一秒内修改不同字段也不能互相覆盖。
5. 配置键不存在和主动置空含义不同，初始化前后都要验证。

---

### Task 1: 新增与别名统一

**Files:** `internal/store/{slug,write,store_test}.go`、`internal/admin/{handlers,post_edit_test}.go`、`internal/mcp/{tools,tools_test}.go`。

**Interfaces:** `store.GenerateSlug(title string) string`、`(*Store).CreatePost(in PostInput) (int64, error)`；保留按 ID 更新及显式导入的 UpsertPost。

- [ ] 新增 `TestConcurrentCreate`（`successes == 1`，胜者标签和正文一致）、`TestGeneratedSlug`（`GenerateSlug("Go 入门") == "Go-入门"`），在两个入口测试同样标题和重复新增。
- [ ] 运行 `go test ./internal/store ./internal/admin ./internal/mcp`，确认缺失接口或生成结果错误。
- [ ] 共用标题、别名、摘要校验；事务内仅 INSERT 并同步标签，唯一冲突返回业务错误；后台与 MCP 新建落到 CreatePost。
- [ ] 复跑三包测试，确认通过并检查改动边界。

### Task 2: 导入冲突与往返

**Files:** `main.go`、`main_test.go`、`internal/content/{frontmatter,frontmatter_test}.go`、`internal/store/{write,store_test}.go`。

**Interfaces:** 使用 Task 1 的 GenerateSlug；新增 `(*Store).ImportPosts(inputs []PostInput) ([]bool, error)`（空 Slug 表示自动生成，返回每项是否新增）；`content.Format(fm FrontMatter, body string) (string, error)` 与 `content.Parse` 互逆。

- [ ] 新增 `TestImportConflict`：自动/自动、自动/显式两种顺序、库内已存在均 `err != nil` 且库内容不变；显式重复导入 `count == 1` 且正文更新。
- [ ] 新增 `TestExportImportRoundTrip` 和 `TestFormatParse`，断言大小写、下划线、长中文、含空格的历史别名、多行摘要、引号、标签、草稿、发布时间和正文往返；映射冲突报错。更新 `TestExportNameRejectsPathTraversal` 文件名期望。
- [ ] 运行 `go test . ./internal/content ./internal/store`，观察缺失接口或数据差异。
- [ ] 解析完整批次，保留文件名与别名来源，检查批内碰撞；一个事务中自动别名仅插入、显式别名可更新，提交后再打印结果。错误关联源文件与别名。
- [ ] 使用 `post-<id>.md`，写前检查目的文件和历史映射碰撞；历史别名仅在导出副本转换并报告。使用版本标记及 JSON 字符串/数组编码特殊元数据，保留旧解析语义，不强加正文末尾换行。
- [ ] 复跑三包测试，核对恢复数量、字段和冲突回滚。

### Task 3: MCP 局部更新与翻页

**Files:** `internal/store/{write,store_test}.go`、`internal/mcp/{tools,tools_test,server}.go`。

**Interfaces:** `(*Store).PatchPost(id int64, patch PostPatch) (*models.Post, error)`，可选字符串及发布状态为指针，标签为可空切片；`listPostsInput.Offset int`。

- [ ] 新增 `TestPatchPreservesOmittedFields`：并发改标题与正文后两者都生效，`nil` 保留、`[]` 清空标签；`TestListOffset`：101 篇取 `offset=100, limit=100` 时 `Count == 1 && Total == 101`，负值报错。
- [ ] 运行 `go test ./internal/store ./internal/mcp`，确认旧实现不满足断言。
- [ ] 在事务内只修改传入字段并按需同步标签，返回同一次写入的结果；工具移除事务外整行读改写。列表透传 offset，保留 limit 默认 20、上限 100。
- [ ] 复跑两包并重复并发测试 `go test ./internal/store -run 'ConcurrentCreate|PatchPreserves' -count=20`。

### Task 4: 后台预览、配置和初始化

**Files:** `templates/admin/editor.html`、`internal/admin/post_edit_test.go`、`internal/site/{site,site_test}.go`、`internal/setup/state_test.go`。

**Interfaces:** 复用现有编辑器 `#editor-preview` 及后台 Markdown 预览；`site.Load`、`setup.State` 签名不变。

- [ ] `TestDraftPreview` 断言草稿编辑页不链接公开文章而可定位后台预览；`TestLoadExplicitEmpty` 对比缺键、置空和非空；`TestStateTransitions` 验证 nil、两种初始值与重复 MarkDone。
- [ ] 运行 `go test ./internal/admin ./internal/site ./internal/setup`，确认草稿和置空用例失败，状态测试应通过。
- [ ] 草稿按钮定位后台实时预览，已发布文章保留公开链接。读取可选配置只在缺键时回退。
- [ ] 复跑三包并确认公开查询仍排除草稿。

### Task 5: 文档、格式与总验收

**Files:** `README.md`、`.gitattributes`、项目 Go 源文件。

- [ ] `gofmt -l .` 确认格式差异；核对 go.mod 的四个直接依赖和 README。
- [ ] 修订依赖、导入冲突与显式更新、历史映射、导出目的目录、MCP offset 和草稿预览说明；Go 文件约定 LF，使用 gofmt 统一格式，不批量重置 Git 索引。
- [ ] `go test -count=1 ./...`、`go vet ./...`、`go build -o "$(mktemp -d)/blog.exe" .` 全部退出 0；`gofmt -l .` 无输出，`git diff --check` 无错误。
- [ ] 检查 `git status --short`，核对已有未跟踪文件和用户改动仍在，记录测试证据、剩余限制及未提交内容。
