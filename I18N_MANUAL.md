# Orin 播放器 多语言（i18n）开发手册

本手册说明前端多语言机制的运行方式、**所有需要翻译的位置**，以及**如何新增一种语言**。
项目支持三语言：简体中文（`zh`）、繁体中文（`zh-TW`）、英文（`en`），零第三方依赖，全部由原生 JS 实现。

> 涉及文件：
> - `frontend/index.html` —— 静态 HTML 文案
> - `frontend/app.js` —— 动态生成的文案 + 词典 + 翻译函数
> - `frontend/style.css` —— 菜单/图标等样式（`.ctx-menu`、`.tab-ic`；改动结构时确认样式未被破坏）
> - `main.go` —— **系统托盘右键菜单**文案（Go 端，见第五节 C，不经过 `t()`，三语言由 `trayLabel()` 维护）

---

## 一、翻译机制：两种用法

整个 i18n 只有两个入口，必须分清用哪个：

### 1. 静态文案 → `data-i18n` 属性（在 index.html 里标）

对**写死在 HTML 里的文字**，给元素加 `data-i18n="key"`。首次加载和语言切换时，
`applyLocale()` 会遍历 HTML 中所有 `[data-i18n]` 元素，用词典里对应语言的值覆盖其文本。

> ⚠️ **`applyLocale()` 不会删除元素内的子元素**（app.js 第 259 行）：它只替换元素内**第一个非空文本节点**，
> 保留 `<svg>`、`<span>` 等子节点。这是为了让带图标的元素（如三个标签页按钮里的 `<svg class="tab-ic">`）在翻译后图标不丢。
> **对含图标的 `data-i18n` 元素**：文字应作为独立的文本节点放在 `<svg>` 后面
> （如 `<button data-i18n="tabList"><svg …/></svg>播放列表</button>`），这样既输出英文又能保留图标。

按属性区分用途：

| 属性 | 作用 | 例子 |
|------|------|------|
| `data-i18n` | 覆盖标签文字 | `<span data-i18n="tabList">播放列表</span>` |
| `data-i18n-placeholder` | 覆盖 `placeholder` | `<input placeholder="…" data-i18n-placeholder="placeholderSearch">` |
| `data-i18n-title` | 覆盖 `title`（悬浮提示） | `<button title="关闭" data-i18n-title="titleClose">` |
| `data-i18n-alt` | 覆盖 `alt`（图片） | （当前未使用） |

### 2. 动态文案 → 调用 `t(key)` 或 `translate(key)`（在 app.js 里写）

对**由 JS 运行时拼出来的字符串**（toast、模板、按钮 title 等），调用翻译函数：

```js
t("key")                 // 取当前语言文本，不带变量
t("key", {n: 5})         // 取文本并把文本里的 {n} 替换成 5
```

词典支持占位符：key 的文案写成 `"已导出 {n} 首"`，调 `t("key",{n:5})` 得到 `"已导出 5 首"`。

---

## 二、⚠️ 最容易踩的坑

### 坑 1：`t` 被“曲目对象”变量遮蔽

翻译函数名是 `t`，但**播放器代码里大量的循环/函数把当前曲目也叫 `t`**
（例如 `const t = tracks[current]`、`for (const t of tracks)`）。如果在这类作用域里写 `t("key")`，
运行时会把曲目对象当函数调用，直接报 `t is not a function` 导致初始化失败。

**规则：**

| 场景 | 用哪个 |
|------|--------|
| 模块顶层、循环外、函数内没有名为 `t` 的曲目变量 | 用 `t("key")` |
| 函数/循环里已有名为 `t` 的曲目对象（会遮蔽全局 `t`） | **必须用 `translate("key")`** |

`const translate = t;`（app.js 第 139 行）就是为此准备的全局别名，该别名不会被曲目变量遮蔽。

**另一个隐蔽陷阱 —— TDZ（暂时性死区）：**
如果一个函数作用域**后面**声明了 `const t = xxx`，那么即便在声明**之前**调用 `t("key")` 也会报
“Cannot access 't' before initialization”。**同一函数作用域内只要存在 `const t`，就一律用 `translate()`。**

> 例：`lyrSaveBtn` 回调里有 `const t = lyricTrack`，所以其中的提示只能用 `translate("lyrSaved")`，不能用 `t(...)`。

### 坑 2：动态维护的元素不要加 `data-i18n`

**症状**：播放歌曲时界面标题是 `歌曲名 — 歌手`（`#tbTitle` + `#tbArtist`），
一切换语言就变成 `未播放 — 歌手` —— 前半段被覆盖回默认文案。

**根因**：`#tbTitle` 的内容是运行时由 JS **动态赋值**的（`renderNowPlaying` 写成当前歌曲名、
停止时写成“未播放”），但 HTML 里却给它挂了 `data-i18n="tbTitle"`。切换语言时
`applyLocale()` 会遍历所有 `[data-i18n]` 元素，把 `#tbTitle` **无条件覆写**成词典 `tbTitle` 的值
（`未播放` / `Not Playing`），于是歌曲名就被冲掉了。

**规则**：**凡是运行时会动态赋值的内容元素，一律不要挂 `data-i18n` 静态属性**。
- 动态文案统一用 JS 调用 `t()` / `translate()` 填写（如 `tbTitle` 停止状态用 `translate("tbTitle")`）。
- 只对**真正写死在 HTML、从不被 JS 改写**的标签文本挂 `data-i18n`。
- 判断方法：搜一下该 `data-i18n` 的元素 id 在 app.js 里是否被 `textContent = ...` 赋值；有就删掉 HTML 里的 `data-i18n`。

> 实际修复：`#tbTitle` 移除 `data-i18n="tbTitle"`；app.js 中 5 处写死的中文“未播放”
> （1 处 `t.title || "未播放"` fallback + 4 处停止/空状态）改为 `translate("tbTitle")`。

---

## 三、⚠️ HTML 结构陷阱：标签闭合 & `display:none` 祖先

翻译要改 `index.html` 的静态文案，而 HTML 结构一旦出错，**和翻译无关**的功能也会一起坏掉。
项目曾因一个 `<div>` 忘记闭合，导致右键菜单弹不出来、三个标签页图标消失，排查点如下：

1. **保持标签闭合平衡**。每次在 `index.html` 增删元素后，检查整个文件的 `<div>` / `</div>`（以及其它标签）数量是否配对。
   - 可用编辑器括号匹配，或数一下顶层容器内开闭标签。曾出现 `.about-version` 的 `</div>` 缺失，使后面所有元素都被错误嵌套进 `<div id="aboutMask">` 内部。

2. **`position:fixed` 元素会被 `display:none` 祖先“吞掉”**。CSS 中 `position:fixed` 的子菜单/浮层，只要它的某个祖先元素是 `display:none`
   （如 `#aboutMask` 这类弹窗遮罩），就不会被渲染——`offsetWidth/offsetHeight` 为 0、`getBoundingClientRect()` 全 0，点了没反应。
   若某个右键菜单或浮层突然不显示，先检查它是否被错误地嵌进了某个收起的遮罩里。

3. **`applyLocale()` 会保留子元素，但整块文字若被其它子元素“抢”了第一个文本节点位**，翻译会落到错误节点。
   最简单且稳妥的做法：把需要翻译的**纯文字**单独保持为元素内的文本节点，图标（`<svg>`）放在它前面。

> 排查小技巧：右键菜单/浮层“点了没反应”时，在 `openCtxMenu` 里打印设置后的 `offsetWidth`/`offsetHeight`——
> 为 0 则说明被 `display:none` 祖先吞掉（结构问题）；不为 0 才是样式或事件问题。

---

## 四、词典结构（存于 app.js）

两个语言对象统一用一个 `t(key)` 读取：

```js
const i18n = {
  zh: { /* 所有 key 的中文（简体）值 */ },
  zh-TW: { /* 所有 key 的中文（繁体）值 */ },
  en: { /* 所有 key 的英文值 */ },
};
```

- **新增语言**：在 `i18n` 里加一个 `xx:` 对象（key 与 zh / zh-TW / en 完全一致）。
- **取值兜底**：`t()` 找不到当前语言就回退 `i18n.zh`，再找不到就返回 key 本身。
- **语言检测**：`uiLang` 取自 `localStorage["orin.lang"]`（app.js 第 135-141 行）：只接受 `'zh'`、`'zh-TW'`、`'en'` 三者；
  否则按 `navigator.languages[0]` 是否以 `zh` 开头判成 `zh`（其中含 `tw`/`hant`/`hk` 时判成 `zh-TW`），否则判成 `en`。
  所以新增语言若要能“自动识别”，需修改这里的判断逻辑（把其它语言前缀也映射到你的新语言对象）。
> ⚠️ **托盘的职责边界**：Go 端 `trayLabel()`（main.go）根据传入的 `lang`（`zh`/`zh-TW`/`en`）返回托盘菜单文案，
> 与前端 `t()` **不是同一套字典**。新增语言时，托盘文案也需在 `trayLabel()` 里同步补（见第五节 C）。

---

## 五、所有需要翻译的位置（完整清单）

> 加一种语言时：**① 在每个`data-i18n`元素所在位置把 html 默认文案补齐；② 在 app.js 词典为每个 key 增加对应语言的值。** 下面是两类位置的完整盘点。

### A. index.html 中的静态文案（`data-i18n*` 全量 key）

按出现顺序（行号随版本可能变动，以 key 为准）：

**标题栏 / 系统按钮**
`tbTitle`、`titleMenu`、`titleMinimize`、`titleMaximize`、`titleClose`
> `tbTitle` 虽在 `#tbTitle`（index.html 第 20 行）出现，但该元素由 JS 动态赋值、**不应挂 `data-i18n`**（见坑 2）。`tbTitle` 仅作为词典 key，供 JS 用 `translate("tbTitle")` 调用。
> 标题栏品牌区现仅显示 `Orin`（`.tb-name`），原 "音乐播放器" 标签（`tbTag`）已移除，词典中不再包含 `tbTag`。

**菜单**
`miOpenFiles`、`miOpenFolder`、`miOpenCD`、`miClear`、`miSettings`、`miAbout`

**音效面板**
`fxTitle`、`fxPresetLabel`、`knobBass`、`knobMid`、`knobTreble`、`knobSpeed`、`knobPitch`、`fxReset`

**三个标签页**
`tabList`、`tabLyrics`、`tabAlbums`（元素内含 `<svg class="tab-ic">` 图标，文字须保持为独立文本节点）

**搜索框**
`placeholderSearch`（placeholder）

**关于对话框**
`modalAbout`（标题）、`titleClose`（关闭按钮 title）、`aboutName`、`aboutDesc`
> `aboutName` 三语言统一显示产品名 `Orin`（原 "Orin 播放器" 已去掉 "播放器" 字样）。`aboutDesc` 描述文案保留 "播放器" 字句、不做改动。
> `aboutVer`（版本号）不含 `data-i18n`，因为其文案带 `{v}` 占位符，`data-i18n` 只能整体替换不能做占位符替换。它由 app.js `openAbout()` 在打开弹窗时用 `t('aboutVer',{v:v})` 动态填充（元素 id 为 `aboutVersion`）。新增语言只需在词典补 `aboutVer` 值即可，无需改 HTML 或 openAbout。

**设置弹窗**
`modalSettings`、`setGroupPersonal`（个性化）、`setGroupPrefs`（偏好）、`setGroupLayout`（布局）、`setGroupAudio`（声卡 / 声音）、
`setLabelTheme`、`optThemeDark`、`optThemeLight`、
`setLabelLang`、`optLangZh`、`optLangZhTW`、`optLangEn`、
`setLabelCover`、`optCoverStatic`、`optCoverDynamic`、`optCoverCD`、`optCoverCassette`、
`setLabelWave`、`optWaveWave`、`optWavePeak`、`optWaveLine`、`optWaveDots`、`optWaveBlocks`、`optWaveLED`、
`setLabelLeftW`、`setLabelWinSize`、`valWinSizeStd`、
`winXXS`、`winXS`、`winS`、`winM`、`winL`、`winXL`（**界面大小六档名称**：小 / 较小 / 标准 / 较大 / 大 / 超大）——由 JS 的 `WIN_KEYS` + `winSizeName()` 通过 `t()` 动态填充，不挂 `data-i18n`（见下方说明）、
`setLabelAutoPlay`、`setLabelRememberPlay`、`setLabelCloseTray`、
`setLabelDevice`、`optDeviceDefault`、`setLabelVolume`

> **界面大小六档（动态文案，不走 `data-i18n`）**：档位名由 `winSizeName(size)`（app.js）读取
> `WIN_KEYS = { xxsmall:"winXXS", xsmall:"winXS", small:"winS", medium:"winM", large:"winL", xlarge:"winXL" }` →
> `t(key)` 得出，在滑条上方名称、`reflectWinSize` 两处显示。切语言时 `applyLocale()` 末尾会补刷这两处。
> 六档在 `zh`/`zh-TW`/`en` 下的取值：小/較小/標準/較大/大/超大；Extra Small/Small/Standard/Medium/Large/Extra Large（“超大”用常规词 Extra Large，而非堆叠的 Extra Extra Large）。

**详细信息弹窗**
`modalProps`（标题）、`titleClose`（关闭按钮 title）、
`propsTitle`、`propsArtist`、`propsAlbum`、`propsAlbumArtist`、`propsGenre`、`propsTrackNo`、
`propsYear`、`propsDuration`、`propsFormat`、`propsBitDepth`、`propsBitrate`、
`propsSample`、`propsChannels`、`propsSize`、`propsModTime`

**右键菜单 ×4**
- 歌曲列表：`ctxSetPlaying`、`ctxPlayNext`、`ctxExport`、`ctxExportMP3`、`ctxRemove`、`ctxReveal`、`ctxProps`
- 歌词：`lyrCopy`、`lyrSave`
- 专辑分组：`grpRemove`
- 播放列表标签：`plMenuRename`、`plMenuClear`、`plMenuDup`、`plMenuDelete`

**CD 封面调整面板**
`copyBtn`（“复制数值”按钮）

> 新增语言时：上面的 key 在 index.html 里**不用改**（`data-i18n` 已标好，`#tbTitle` 除外），只需在词典对象里为每个 key 补该语言的文案即可。

### B. app.js 中的动态文案（`t()` / `translate()` 调用点，全量）

**按钮 title、播放状态**
`plNext`、`plAll`、`plNew`、`titlePause`、`titlePlay`（播放/暂停按钮动态 title）；`tbTitle`（标题栏曲目名/未播放状态）

**CD 封面调整**
`switchToCD`、`copiedValue`

**音频 CD**
`cdNotDetected`、`cdLoaded`（带 `{n}`）

**导出 MP3 / 播放列表**
`exporting`、`exportEmpty`、`exportM3UDone`（`{n}`）、`exportFail`、
`exportMP3Fail`、`exportMP3Done`、`pickDirFail`、
`exportBatchFail`、`exportBatchDone`（`{ok}`/`{failed}`）、`exportBatchDone2`（`{n}`）

**空列表 / 统计信息**
`emptyHint1`、`emptyHint2`、`emptyHint3`、`listInfoUnit`

**播放统计面板（趋势图 / 排行，`translate()`）**
`statsChartMonth`（趋势图时间轴月份后缀：zh / zh-TW 为 `月`，en 为空串不显示；也用于悬停提示 `2026-11 · 5 times`/`2026-11月 · 5 次`，配合 `donutTimes`）

**渲染列表（renderQueue / renderNowPlaying）—— 务必用 `translate()`**
`unknownArtist`、`unknownAlbum`、`grpCountUnit`、`trackFav`、`trackRating`

**播放列表相关**
`notifyFavAdd`、`notifyAlbumAdd`、`plFav`、`plAlbums`、`plDefault`

**其它 toast**
`readonlyNoClear`、`grpRemoved`（`{n}`）、`lyrCopied`、`copyFail`、`lyrSaved`、`saveFail`、`removedN`（`{n}`）

**详细信息弹窗声道值（openProps）—— 用 `translate()`**
`chStereo`、`chMono`、`chCount`

### C. 系统托盘右键菜单（Go 端 `main.go`，不经过 `t()`）

系统托盘（右下角）右键菜单共 3 项 + 分隔线，文案在 **Go 端**通过 `trayLabel(lang, key)` 维护，
**不走前端 `t()` 字典**。菜单在启动和语言切换时由 `buildTrayMenu(lang)` 重建（`sysTray.SetMenu`），
语言来源是前端 `Call.ByID(MID.setLang, uiLang)` 通知 Go 的 `SetLanguage()`。

| key | zh | zh-TW | en |
|-----|----|-------|----|
| `open`（打开Orin） | 打开Orin | 開啟Orin | Open Orin |
| `settings`（设置） | 设置 | 設定 | Settings |
| `quit`（退出） | 退出 | 退出 | Quit |

**规则：**
- `trayLabel(lang, key)`（main.go）默认返回中文，`switch lang` 命中 `en` / `zh-TW` 时返回对应翻译。
- **新增语言**：在 `trayLabel()` 的 `switch` 里增加对应 `case`，为 open/settings/quit 三键补齐新语言文案。
- 启动时先以中文 `buildTrayMenu("zh")` 构建；前端加载后按 `uiLang` 调 `SetLanguage` 重建，保证托盘跟随用户语言。
- 切换语言（设置弹窗下拉）时前端同样会调 `SetLanguage` 重建托盘菜单。

---

## 六、新增一种语言 —— 操作步骤

以新增法语（`fr`）为例：

1. **在 `i18n` 对象里追加** `fr: { ... }`，把 `en` 对象的所有 key 复制过来，值替换成法语。
   - 位置：app.js 里 `en: { ... }` 的后面、`};` 之前。
   - 注意 key 必须与 zh / zh-TW / en **完全一致**，缺一个就会回退中文或在调用处显示 key 名。

2. **语言选项（可选）**：在设置弹窗的“语言”下拉里加一个 `<option value="fr" data-i18n="optLangFr">Français</option>`，
   并在词典加 `optLangFr` 的新语言名。
   → 同时把语言检测逻辑（app.js 第 135-141 行）扩展：
   ```js
   const sys = (navigator.languages && navigator.languages[0] || navigator.language || 'zh').toLowerCase();
   return sys.startsWith('zh') ? (sys.indexOf('tw')>=0 ? 'zh-TW':'zh')
        : sys.startsWith('fr') ? 'fr'
        : 'en';
   ```

3. **托盘文案（若涉及）**：在 `main.go` 的 `trayLabel()` 里为 open/settings/quit 三键补 `fr` 分支（见第五节 C）。

4. **验证**：
   - `frontend` 任一改动后，运行 `build.ps1` 重新打包（产物 `orin.exe`）。
   - 重启 `orin.exe` → 查 `orin-crash.log`，若有 `init failed: t is not a function` 即为“t 遮蔽 / TDZ”类问题，把对应作用域的 `t(...)` 改成 `translate(...)`。
   - 界面上切换语言，逐个核对第五节（“所有需要翻译的位置”）的清单项（含设置弹窗**大标题**与**界面大小六档名称**、系统托盘右键菜单文案）。
   - **结构回归检查**：确认右键菜单（歌曲行 / 播放列表标签 / 歌词 / 专辑分组）能正常弹出，三个标签页前的图标仍显示——两者一旦丢失，多半是 `index.html` 标签闭合失衡或元素被嵌入 `display:none` 祖先（见第三节）。
   - **动态元素回归检查**：播放中切换语言，标题栏应保持 `歌曲名 — 歌手`（不被冲成“未播放”，见坑 2）。

---

## 七、修改时的自查清单

- [ ] 静态文案是否加了正确的 `data-i18n` / `-title` / `-placeholder`？
- [ ] `data-i18n` 元素是否保持了纯文本节点（图标用 `<svg>` 放前面），避免被 `applyLocale()` 误标到子节点？
- [ ] 该元素是否会被 JS 动态赋值？如果是，**不要加 `data-i18n`**，改用 `t()` / `translate()` 填写（见坑 2）。
- [ ] 动态字符串是否用了 `t()` / `translate()`，没有再写死中文？
- [ ] 设置弹窗的**大类标题**（`setGroupPersonal` / `setGroupPrefs` / `setGroupLayout` / `setGroupAudio`）是否已在词典三语言补齐？
- [ ] 界面大小**六档名称**（`winXXS`…`winXL`）是否已在词典三语言补齐，并通过 `winSizeName()` 显示（未挂 `data-i18n`）？
- [ ] 系统托盘菜单文案是否在 `main.go` 的 `trayLabel()` 三语言补齐？
- [ ] 在存在曲目变量 `t` 或同作用域有 `const t` 的地方，是否用了 `translate()`？
- [ ] 词典里新 key 是否同时补了 `zh`/`zh-TW`/`en`（以及新增语言）？
- [ ] 带变量的文案是否用 `t(key,{...})`，且 key 文案里有对应的 `{占位符}`？
- [ ] 改完 `index.html` 后 `<div>` / `</div>` 是否闭合平衡？是否有元素被错误嵌套进 `display:none` 的遮罩？
- [ ] 改完是否 `build.ps1` + 重启 + 查 `orin-crash.log` + 回归右键菜单、图标与播放中切语言的标题、托盘菜单语言？
