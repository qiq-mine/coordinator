# api 部署手册

适用：Linux / Windows。版本目录 + current 切换，回滚只切回 previous。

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
  windows:
    precheck:
      - name: 磁盘余量大于 10%
        run: |
          $d = (Get-Item {{dir}}).PSDrive
          if (($d.Free / ($d.Free + $d.Used)) -lt 0.1) { throw "low disk" }
    deploy:
      - name: 记录当前版本
        run: |
          $cur = Join-Path {{dir}} 'current'
          $prev = Join-Path {{dir}} ('previous.' + {{planID}})
          if (Test-Path $cur) { (Get-Item $cur).Target | Set-Content $prev } else { 'none' | Set-Content $prev }
      - name: 下载产物并校验
        timeout: 30m
        run: |
          $rel = Join-Path {{dir}} 'releases'; New-Item -ItemType Directory -Force $rel | Out-Null
          $part = Join-Path $rel ({{version}} + '.zip.part')
          curl.exe -fSL --netrc-optional -C - --retry 3 -o $part {{artifactUrl}}
          if ($LASTEXITCODE -ne 0) { throw "download failed" }
          if ((Get-FileHash $part -Algorithm SHA256).Hash -ne {{artifactSha256}}) { throw "sha256 mismatch" }
          Move-Item -Force $part (Join-Path $rel ({{version}} + '.zip'))
      - name: 解压到版本目录
        run: |
          $rel = Join-Path {{dir}} 'releases'; $dst = Join-Path $rel {{version}}
          if (-not (Test-Path $dst)) {
            $tmp = $dst + '.tmp'; if (Test-Path $tmp) { Remove-Item -Recurse -Force $tmp }
            Expand-Archive -Path ($dst + '.zip') -DestinationPath $tmp
            Rename-Item $tmp $dst
          }
      - name: 切换并重启
        run: |
          $cur = Join-Path {{dir}} 'current'
          if (Test-Path $cur) { (Get-Item $cur).Delete() }
          New-Item -ItemType Junction -Path $cur -Target (Join-Path {{dir}} ('releases\' + {{version}})) | Out-Null
          Restart-Service -Name {{service}}
    verify:
      - name: 健康检查
        run: |
          $r = Invoke-WebRequest -UseBasicParsing -Uri {{healthUrl}} -TimeoutSec 15
          if ($r.StatusCode -lt 200 -or $r.StatusCode -ge 400) { throw "bad status $($r.StatusCode)" }
    rollback:
      - name: 切回上一版
        run: |
          $prevFile = Join-Path {{dir}} ('previous.' + {{planID}})
          $prev = if (Test-Path $prevFile) { (Get-Content $prevFile -Raw).Trim() } else { 'missing' }
          if ($prev -in @('none', 'missing')) { throw "no previous release: $prev" }
          $cur = Join-Path {{dir}} 'current'
          if (Test-Path $cur) { (Get-Item $cur).Delete() }
          New-Item -ItemType Junction -Path $cur -Target $prev | Out-Null
          Restart-Service -Name {{service}}
```
