# portal 本机模拟部署手册

适用：macOS 本机 SSH 模拟。命令按 Darwin 可用工具编写，目录结构仍是版本目录切换。

## 说明
- 服务由 `portalctl` 管理，从 `{{dir}}/current` 读版本。
- 产物从本机 HTTP 产物源拉取，并用 `shasum -a 256` 校验。

## 步骤
```yaml coordinator-runbook
os:
  linux:
    precheck:
      - name: 磁盘余量大于 10%
        timeout: 30s
        run: df -P {{dir}} | awk 'NR==2 { exit ($5+0 > 90) }'
    deploy:
      - name: 记录当前版本
        run: |
          set -e
          cd {{dir}}
          if [ -L current ]; then readlink current > previous.{{planID}}; else echo none > previous.{{planID}}; fi
      - name: 下载产物并校验
        timeout: 5m
        run: |
          set -e
          mkdir -p {{dir}}/releases && cd {{dir}}/releases
          curl -fSL -C - --retry 3 -o {{version}}.tar.gz.part {{artifactUrl}}
          printf '%s  %s\n' {{artifactSha256}} {{version}}.tar.gz.part | shasum -a 256 -c -
          mv {{version}}.tar.gz.part {{version}}.tar.gz
      - name: 解压到版本目录
        run: |
          set -e
          cd {{dir}}/releases
          if [ ! -d {{version}} ]; then
            rm -rf {{version}}.tmp && mkdir {{version}}.tmp
            tar -xzf {{version}}.tar.gz -C {{version}}.tmp
            mv {{version}}.tmp {{version}}
          fi
      - name: 切换并重启
        run: |
          set -e
          cd {{dir}}
          ln -sfn releases/{{version}} current
          /Users/lume/coordinator-sim/bin/portalctl {{dir}} {{port}} restart
    verify:
      - name: 健康检查
        timeout: 1m
        run: curl -fsS -o /dev/null -w '%{http_code}' {{healthUrl}}
    rollback:
      - name: 切回上一版
        run: |
          set -e
          cd {{dir}}
          prev=$(cat previous.{{planID}} 2>/dev/null || echo missing)
          case "$prev" in none|missing) echo "no previous release: $prev"; exit 1;; esac
          ln -sfn "$prev" current
          /Users/lume/coordinator-sim/bin/portalctl {{dir}} {{port}} restart
```
