# portal 部署手册

适用：Linux。产物由 CI 构建后放到产物存储，目标机按版本目录切换。

## 说明
- 服务由 systemd 管理，单元名 portal，从 {{dir}}/current 运行。
- 下载凭据预置在目标机，命令只引用 `--netrc-optional`。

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
        timeout: 30m
        run: |
          set -e
          mkdir -p {{dir}}/releases && cd {{dir}}/releases
          curl -fSL --netrc-optional -C - --retry 3 -o {{version}}.tar.gz.part {{artifactUrl}}
          printf '%s  %s\n' {{artifactSha256}} {{version}}.tar.gz.part | sha256sum -c -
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
          ln -sfn releases/{{version}} current.new && mv -Tf current.new current
          sudo systemctl restart {{service}}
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
          ln -sfn "$prev" current.new && mv -Tf current.new current
          sudo systemctl restart {{service}}
```
