$ErrorActionPreference = "Stop"
$p = Join-Path $PSScriptRoot "frontend\index.html"
$s = [System.IO.File]::ReadAllText($p)

# 记录替换是否成功
$report = @()

function Rep($old, $new) {
  if ($s.Contains($old)) { $script:s = $s.Replace($old, $new); $script:report += "OK  : " + $old.Substring(0, [math]::Min(40,$old.Length)) }
  else { $script:report += "MISS: " + $old.Substring(0, [math]::Min(40,$old.Length)) }
}

# ===== 关于对话框 =====
Rep('<span class="modal-title">关于</span>', '<span class="modal-title" data-i18n="modalAbout">关于</span>')
Rep('<button class="modal-close" id="btnAboutClose" title="关闭">✕</button>', '<button class="modal-close" id="btnAboutClose" title="关闭" data-i18n-title="titleClose">✕</button>')
Rep('<div class="about-name">Orin 播放器</div>', '<div class="about-name" data-i18n="aboutName">Orin 播放器</div>')
Rep('<div class="about-version">版本 1.3.0</div>', '<div class="about-version" id="aboutVersion"></div>')
Rep('<div class="about-desc">简洁、沉浸式的本地音乐播放器，支持 FLAC / APE / WAV / MP3 等格式解码，"唱机 / 唱片 / CD / 磁带"多种播放界面。</div>', '<div class="about-desc" data-i18n="aboutDesc">简洁、沉浸式的本地音乐播放器，支持 FLAC / APE / WAV / MP3 等格式解码，多种播放界面。</div>')

# ===== 详细信息对话框 =====
Rep('<span class="modal-title">详细信息</span>', '<span class="modal-title" data-i18n="modalProps">详细信息</span>')
Rep('<button class="modal-close" id="btnPropsClose" title="关闭">✕</button>', '<button class="modal-close" id="btnPropsClose" title="关闭" data-i18n-title="titleClose">✕</button>')
Rep('<span class="props-k">标题</span>', '<span class="props-k" data-i18n="propsTitle">标题</span>')
Rep('<span class="props-k">艺术家</span>', '<span class="props-k" data-i18n="propsArtist">艺术家</span>')
Rep('<span class="props-k">专辑艺术家</span>', '<span class="props-k" data-i18n="propsAlbumArtist">专辑艺术家</span>')
Rep('<span class="props-k">专辑</span>', '<span class="props-k" data-i18n="propsAlbum">专辑</span>')
Rep('<span class="props-k">流派</span>', '<span class="props-k" data-i18n="propsGenre">流派</span>')
Rep('<span class="props-k">音轨</span>', '<span class="props-k" data-i18n="propsTrackNo">音轨</span>')
Rep('<span class="props-k">年份</span>', '<span class="props-k" data-i18n="propsYear">年份</span>')
Rep('<span class="props-k">时长</span>', '<span class="props-k" data-i18n="propsDuration">时长</span>')
Rep('<span class="props-k">格式 / 编码</span>', '<span class="props-k" data-i18n="propsFormat">格式 / 编码</span>')
Rep('<span class="props-k">位深</span>', '<span class="props-k" data-i18n="propsBitDepth">位深</span>')
Rep('<span class="props-k">比特率</span>', '<span class="props-k" data-i18n="propsBitrate">比特率</span>')
Rep('<span class="props-k">采样率</span>', '<span class="props-k" data-i18n="propsSample">采样率</span>')
Rep('<span class="props-k">声道</span>', '<span class="props-k" data-i18n="propsChannels">声道</span>')
Rep('<span class="props-k">文件大小</span>', '<span class="props-k" data-i18n="propsSize">文件大小</span>')
Rep('<span class="props-k">修改时间</span>', '<span class="props-k" data-i18n="propsModTime">修改时间</span>')

# ===== 歌曲列表右键菜单 ctxMenu =====
Rep('<div class="ctx-item" id="ctxSetPlaying">设为正在播放</div>', '<div class="ctx-item" id="ctxSetPlaying" data-i18n="ctxSetPlaying">设为正在播放</div>')
Rep('<div class="ctx-item" id="ctxPlayNext">下一首播放</div>', '<div class="ctx-item" id="ctxPlayNext" data-i18n="ctxPlayNext">下一首播放</div>')
Rep('<div class="ctx-item" id="ctxExport">导出播放列表</div>', '<div class="ctx-item" id="ctxExport" data-i18n="ctxExport">导出播放列表</div>')
Rep('<div class="ctx-item" id="ctxExportMP3">导出 MP3</div>', '<div class="ctx-item" id="ctxExportMP3" data-i18n="ctxExportMP3">导出 MP3</div>')
Rep('<div class="ctx-item danger" id="ctxRemove">从列表中移除</div>', '<div class="ctx-item danger" id="ctxRemove" data-i18n="ctxRemove">从列表中移除</div>')

# ===== 歌词右键菜单 lyrMenu =====
Rep('<div class="ctx-item" id="lyrCopy">复制歌词</div>', '<div class="ctx-item" id="lyrCopy" data-i18n="lyrCopy">复制歌词</div>')
Rep('<div class="ctx-item" id="lyrSave">下载歌词到本地</div>', '<div class="ctx-item" id="lyrSave" data-i18n="lyrSave">下载歌词到本地</div>')

# ===== 分组右键菜单 grpMenu =====
Rep('<div class="ctx-item danger" id="grpRemove">整组从列表中移除</div>', '<div class="ctx-item danger" id="grpRemove" data-i18n="grpRemove">整组从列表中移除</div>')

# ===== 播放列表标签右键菜单 plMenu =====
Rep('<div class="ctx-item" id="plMenuRename">重命名</div>', '<div class="ctx-item" id="plMenuRename" data-i18n="plMenuRename">重命名</div>')
Rep('<div class="ctx-item" id="plMenuClear">清空本列表</div>', '<div class="ctx-item" id="plMenuClear" data-i18n="plMenuClear">清空本列表</div>')
Rep('<div class="ctx-item" id="plMenuDup">复制列表</div>', '<div class="ctx-item" id="plMenuDup" data-i18n="plMenuDup">复制列表</div>')
Rep('<div class="ctx-item danger" id="plMenuDelete">删除列表</div>', '<div class="ctx-item danger" id="plMenuDelete" data-i18n="plMenuDelete">删除列表</div>')

[System.IO.File]::WriteAllText($p, $s)
"data-i18n 次数: " + ([regex]::Matches($s,'data-i18n')).Count
"===== 结果 ====="
$report
