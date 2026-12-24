# portal Windows 部署手册

```yaml coordinator-runbook
os:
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
