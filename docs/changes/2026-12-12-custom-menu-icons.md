# 自定义菜单图标维护

适用于 Sub2「系统设置 → 通用设置 → 自定义菜单页面」。侧栏中的「降智检测」「配置教程」「生图网站」由正式站的自定义菜单管理。图标由 Sub2 渲染，排查时无需登录或改动链接指向的网站。

## 先看用户缺了什么

| 现象 | 检查项 |
| --- | --- |
| 整个入口没有了 | 在菜单项找「可见角色」。普通用户应为 `user`。检查 `/api/v1/settings/public` 的 `data.custom_menu_items` 和页面注入的 `window.__APP_CONFIG__.custom_menu_items` 是否都包含该项。管理员专属菜单不会下发给普通用户。 |
| 文字在，图标空白 | 查看 `icon_svg` 有无内容、清理后是否仍有图形、填充或描边颜色是否和背景一致。分别切换浅色、深色和选中状态。 |
| 管理员更新后能看到，旧标签页没有变化 | 从新标签或刷新后复查。前端会复用已加载的公共设置。核对两份公开数据后再判断是否需要排查代理缓存。 |
| 只有页面 URL，没有原图 | `url` 指向目标页面。已上传的图标源码单独保存在 `settings` 的 `custom_menu_items[].icon_svg`，可按下文导出。只有目标链接、没有保存的 SVG 或备份时，无法从链接确定原图。 |

## 恢复和替换图标

1. 先保留现有图标副本。下方 PowerShell 7 示例只读正式站公开设置，导出三个固定名称的图标到本机 E 盘新目录。无需管理员密钥。仅导出配置中已有的公开 SVG，不请求目标页面。
2. 用文本编辑器检查单色图标。把写死的白色 `fill="#ffffff"` 改成 `fill="currentColor"`，需要跟随主题的描边可使用 `stroke="currentColor"`。保留路径、`viewBox`、`fill="none"` 和刻意设计的多色区域。保留一份原件用于回退。
3. 在对应菜单的「SVG 图标」下点击「上传 SVG」，选择修正文件，最后点「保存设置」。页面 URL、顺序和可见角色保持原值。单个 SVG 源码需在 10 KiB 以内。更新图标无需构建镜像或重启应用。
4. 刷新普通用户页面，检查三个入口在浅色、深色和选中时的可见性。对照公开接口与页面注入数据，确认两处 `icon_svg` 都已更新。若图形失真，重新上传对应原件并保存。

```powershell
. 'E:\sub2二次开发项目\tools\project-env.ps1'
Set-Location -LiteralPath 'E:\sub2二次开发项目'
$public = Invoke-RestMethod -Uri 'https://api.tangguo.xin/api/v1/settings/public' -TimeoutSec 15
$folder = Join-Path (Get-Location) ('output/menu-svg-' + (Get-Date -Format 'yyyyMMdd-HHmmss-fff'))
New-Item -ItemType Directory -Path $folder -ErrorAction Stop | Out-Null
foreach ($label in '降智检测', '配置教程', '生图网站') {
    $items = @($public.data.custom_menu_items | Where-Object { $_.label -eq $label })
    if ($items.Count -ne 1 -or [string]::IsNullOrWhiteSpace($items[0].icon_svg)) {
        Write-Warning "跳过 $label，未找到唯一且含图标的公开菜单项"
        continue
    }
    $target = Join-Path $folder "$label.svg"
    Set-Content -LiteralPath $target -Value $items[0].icon_svg -NoNewline -Encoding utf8NoBOM
}
Get-ChildItem -LiteralPath $folder -File | Select-Object Name, Length, FullName
```

## 2026-12-12 正式站复核

原有三项均为普通用户可见，五条路径的填充均固定为白色。浅色侧栏也是白色，图形与底色重合。管理员个人区和普通用户侧栏使用相同的公开菜单与 SVG 清理逻辑，主题由各浏览器独立保存。

已从公开配置导出源码，仅修改填充色。用项目的 DOMPurify SVG 配置核对清理前后的图形路径，五条路径均保持不变。17:49:26（北京时间）菜单配置已更新。随后核对数据库、正式站公开接口及 `/dashboard` 的页面注入数据，三项均为 `user`，接口和注入内容与本机修正版逐字节相同。未登录真实用户账号做视觉验收。

| 菜单 | 路径数 | 修正版字节数 | SHA-256 前 12 位 |
| --- | ---: | ---: | --- |
| 降智检测 | 1 | 5634 | `0f63c6fceb13` |
| 配置教程 | 1 | 666 | `af4618d1ce48` |
| 生图网站 | 3 | 1344 | `a5ab22738df6` |

本机修正版保存在 `output/sub2-menu-icons-20261212/`，该目录不随 Git 分发。其他机器可用上面的脚本导出当时生效的版本。校验值对应本次保存的 UTF-8 文本，不含 BOM 或额外换行。

## 代码入口

- [菜单表单](../../frontend/src/views/admin/SettingsView.vue)和[上传组件](../../frontend/src/components/common/ImageUpload.vue)负责读取 SVG 文件文本。[后端保存校验](../../backend/internal/handler/admin/setting_handler_update.go)限制图标大小。
- [公开接口](../../backend/internal/handler/dto/settings.go)和[页面注入](../../backend/internal/service/setting_public.go)按角色过滤菜单。[前端设置缓存](../../frontend/src/stores/app.ts)优先读取注入配置。
- [侧栏](../../frontend/src/components/layout/AppSidebar.vue)调用 [SVG 清理函数](../../frontend/src/utils/sanitize.ts)再渲染，底色和文字颜色见[主题样式](../../frontend/src/style.css)。
