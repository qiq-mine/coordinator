# coordinator

AI Native 的发布与维护工具：懂所有项目和机器的维护者。出计划，一次批准，执行与验证，经验沉淀。

需求与设计结论见 [docs/requirements.md](docs/requirements.md)，技术方案见 [docs/design.md](docs/design.md)，前端视觉规范见 [DESIGN.md](DESIGN.md)。

## 构建与测试

`web/dist/` 不纳入版本控制，Go 二进制通过 `//go:embed all:dist` 内嵌前端资源。干净检出后请先构建前端：

```bash
pnpm --dir web install
make web-build   # 生成 web/dist/
make test        # 运行 go test -race ./...
make vet         # 运行 go vet ./...
make build       # 构建单二进制 bin/coordinator（自动依赖 web-build）
```
