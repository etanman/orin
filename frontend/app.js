// ===== Orin — 前端主逻辑 =====

// macOS 走系统原生标题栏（左上角原生交通灯按钮），样式与布局需按平台切换；
// Windows / Linux 保持原有的无边框自绘标题栏（右上角最小化/最大化/关闭）。
const IS_MAC = /Macintosh/.test(navigator.userAgent) && !/iPhone|iPad|iPod/.test(navigator.userAgent);
if (IS_MAC) document.body.classList.add("mac");
// Windows(WASAPI) 才有“共享/独占”输出模式；macOS(CoreAudio)/Linux(PulseAudio/ALSA)
// 无此概念，设置面板里该选项应隐藏（见初始化处对 setAudioModeRow 的处理）。
const IS_WINDOWS = /Windows/i.test(navigator.userAgent);

let Call, Events, Dialogs;
let tracks = [];        // 完整播放列表（Go 返回顺序）
let viewTracks = [];    // 当前显示的（搜索过滤后 + 拖动重排）
let collapsedGroups = new Set(); // 已折叠（收纳）的专辑分组 key 集合
let current = -1;       // 当前播放索引（指向 tracks）
let playingTrack = null; // 正在播放的曲目对象引用（跨列表切换不丢失，供切回定位/自动切歌）
let playListId = null;   // 播放队列所属列表 id（开始播放时确定；只切列表查看不会改变它）
let listScrollPos = {}; // { listId: 竖向滚动位置 } 记住每个列表的滚动位置，切换标签时恢复
let selected = -1;      // 列表中高亮选中的曲目索引（单击只改变高亮，不改播放信息）；多选时作为锚点
const selTracks = new Set(); // 多选集合（Ctrl 切换 / Shift 连选），存曲目对象引用，重排后无需修正
let ctxTarget = -1;     // 右键菜单指向的曲目索引
let ambientEpoch = 0;   // 每次生成背景自增，让同一封面每次播放光斑布局也不同
let ctxMenuEl, ctxRemoveBtn, ctxRevealBtn, ctxPropsBtn, ctxPlayNextBtn, ctxSetPlayingBtn;
let lyrics = [];        // [{time ms, text}]
let lyricsSource = "";
let lyricTrack = null;  // 当前歌词对应的曲目（用于下载到本地）
let playMode = "off";   // off | all | one | shuffle（随机也是循环的一种，合并为一个按钮）
let autoPlay = false;   // 添加 / 打开后是否自动播放
let rememberPlay = localStorage.getItem("orin.rememberPlay") === "1"; // 记住上次播放状态（曲目+进度），默认关
let pendingInsertIdx = -1; // 外部文件拖到列表某位置时记录的插入点（-1=追加到末尾）
let col1 = null, col2 = null;
let lastWave = null; // 频谱数据（[64]，0..1），由 playback-state 推送（提前声明：时钟绘制用到，避免 TDZ）

// ===== 播放统计（近 12 个月）=====
let stats = null;        // 从后端加载的统计结构 {bySong,byArtist,byAlbum,monthly,songMeta,lastAt}
let statsScope = "song"; // 霓虹拨杆当前档位: song | artist | album
let statTrackKey = null; // 当前正在统计的曲目 key（title\vartist）
let statListened = 0;    // 当前曲已完整收听的累计秒数
let statLastPos = 0;     // 上一帧播放位置（用于累计已听时长）
let statDone = false;    // 当前曲是否已记过一次完成播放
const STAT_MONTHS = 12;
let statsChartData = null; // 曲线绘制后缓存的数据点，供悬停提示使用

function statsMonth(d) {
  return d.getFullYear() + "-" + String(d.getMonth() + 1).padStart(2, "0");
}
let audio = document.getElementById("audio");

// ===== 多播放列表（foobar 风格）=====
// playlists：全部列表；activeListId：当前激活列表 id。
// tracks/current/viewTracks 等既有全局仍指向“激活列表”的曲目，切换列表时整体搬运。
let playlists = [];        // [{id,name,readonly,tracks:[]}]
let activeListId = null;   // 当前激活列表 id
let favTracks = [];        // “我喜爱的”完整曲目集：独立落盘（favtracks.json），
                           // 使从临时列表（专辑/文件夹播放，readonly 不落盘）点的心在重启后仍保留
let plNewSeq = 0;          // 自动命名序号（播放列表 N）
function plActive() { return playlists.find(p => p.id === activeListId) || playlists[0] || null; }
function plIsReadonly() { const a = plActive(); return !!(a && a.readonly); }
function plActiveIndex() { return playlists.findIndex(p => p.id === activeListId); }
function plGenId() { return "pl-" + Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 7); }
function plNextName() {
  const used = new Set(playlists.map(p => p.name));
  let n = plNewSeq + 1;
  const prefix = t('plNext') + ' ';
  while (used.has(prefix + n)) n++;
  plNewSeq = n;
  return prefix + n;
}
// 把当前全局 tracks 写回激活列表（凡整体替换 tracks 处需调用，保持数组绑定一致）
function commitTracks() { const a = plActive(); if (a) a.tracks = tracks; }
// 新建一个空列表并切换过去
  function plNew(init) {
    const p = { id: plGenId(), name: init && init.name ? init.name : plNextName(), readonly: !!(init && init.readonly), tracks: [] };
    playlists.push(p);
    switchPlaylist(p.id);
    renderPlaylistTabs();
    plRevealTab(p.id); // 若新标签落在隐藏/溢出区域，自动滚动到可见区
    persistTracks(); // 立即落盘，确保新建的列表（即便为空）在重启后仍存在
    return p;
  }
let playing = false;         // 播放引擎是否正在播放（由 playback-state 事件驱动）
let stopped = false;         // 是否处于“停止”状态（停止后播放器已被释放，需重新 Play 才能继续）
let currentVolume = 0.8;     // 最后设置的音量（0..1，本地缓存）

// ===== Wails 绑定 ID 计算（fnv32a，与 Go hash/fnv 一致）=====
function fnv32a(str) {
  let h = 0x811c9dc5;
  for (let i = 0; i < str.length; i++) {
    h ^= str.charCodeAt(i);
    h = (h + ((h << 1) + (h << 4) + (h << 7) + (h << 8) + (h << 24))) >>> 0;
  }
  return h >>> 0;
}
// FQN = "main.TypeName.MethodName"（methodID 需为数字，与 Go uint32 匹配）
const MID = {
  appMin: fnv32a("main.AppService.Minimize"),
  appMax: fnv32a("main.AppService.Maximize"),
  appClose: fnv32a("main.AppService.Close"),
  appVer: fnv32a("main.AppService.GetAppVersion"),
  openURL: fnv32a("main.AppService.OpenURL"),
  getWinSize: fnv32a("main.AppService.GetWindowSize"),
  setWinSize: fnv32a("main.AppService.SetWindowSize"),
  open: fnv32a("main.LibraryService.OpenPaths"),
  scan: fnv32a("main.LibraryService.ScanFolder"),
  cover: fnv32a("main.LibraryService.GetCover"),
  meta: fnv32a("main.LibraryService.GetMetadata"),
  reveal: fnv32a("main.LibraryService.RevealInExplorer"),
  fileInfo: fnv32a("main.LibraryService.GetFileInfo"),
  saveLib: fnv32a("main.LibraryService.SaveLibrary"),
  loadLib: fnv32a("main.LibraryService.LoadLibrary"),
  saveFavOrder: fnv32a("main.LibraryService.SaveFavOrder"),
  loadFavOrder: fnv32a("main.LibraryService.LoadFavOrder"),
  saveFavTracks: fnv32a("main.LibraryService.SaveFavTracks"),
  loadFavTracks: fnv32a("main.LibraryService.LoadFavTracks"),
  pickMP3Path: fnv32a("main.LibraryService.PickMP3SavePath"),
  exportMP3To: fnv32a("main.LibraryService.ExportMP3To"),
  pickMP3Dir: fnv32a("main.LibraryService.PickMP3BatchDir"),
  exportMP3Batch: fnv32a("main.LibraryService.ExportMP3Batch"),
  cancelMP3Export: fnv32a("main.LibraryService.CancelMP3Export"),
  // CD 播放（MCI cdaudio，音频 CD 由光驱硬件播放）
  cdOpen: fnv32a("main.CDService.OpenCD"),
  cdPlay: fnv32a("main.CDService.Play"),
  cdPause: fnv32a("main.CDService.Pause"),
  cdResume: fnv32a("main.CDService.Resume"),
  cdToggle: fnv32a("main.CDService.TogglePlay"),
  cdStop: fnv32a("main.CDService.Stop"),
  cdSeek: fnv32a("main.CDService.Seek"),
  cdState: fnv32a("main.CDService.CDState"),
  cdEject: fnv32a("main.CDService.Eject"),
  lyrics: fnv32a("main.LyricsService.GetLyrics"),
  saveLyrics: fnv32a("main.LyricsService.SaveLyricsToLibrary"),
  lrForce: fnv32a("main.LyricsService.LyricsForce"),
  // 播放引擎（Go 后端 oto 直送声卡）
  play: fnv32a("main.AudioService.Play"),
  pause: fnv32a("main.AudioService.Pause"),
  resume: fnv32a("main.AudioService.Resume"),
  toggle: fnv32a("main.AudioService.TogglePlay"),
  stop: fnv32a("main.AudioService.Stop"),
  seek: fnv32a("main.AudioService.Seek"),
  setVolume: fnv32a("main.AudioService.SetVolume"),
  getVolume: fnv32a("main.AudioService.GetVolume"),
  setEQ: fnv32a("main.AudioService.SetEQ"),
  setTone: fnv32a("main.AudioService.SetTone"),
  setEQMode: fnv32a("main.AudioService.SetEQMode"),
  setSpeed: fnv32a("main.AudioService.SetSpeed"),
  setPitch: fnv32a("main.AudioService.SetPitch"),
  applyOutputSampleRate: fnv32a("main.AudioService.ApplyOutputSampleRate"),
  getAudioMode: fnv32a("main.AudioService.GetAudioMode"),
  setAudioMode: fnv32a("main.AudioService.SetAudioMode"),
  getCloseToTray: fnv32a("main.AppService.GetCloseToTray"),
  setCloseToTray: fnv32a("main.AppService.SetCloseToTray"),
  getSettings: fnv32a("main.AppService.GetAppSettings"),
  setSettings: fnv32a("main.AppService.SetAppSettings"),
  getLastPlay: fnv32a("main.AppService.GetLastPlay"),
  setLastPlay: fnv32a("main.AppService.SetLastPlay"),
  statsLoad: fnv32a("main.AppService.GetPlayStats"),
  statsSave: fnv32a("main.AppService.SetPlayStats"),
  getAudioDevices: fnv32a("main.AppService.GetAudioDevices"),
  getAudioDevice: fnv32a("main.AppService.GetAudioDevice"),
  setAudioDevice: fnv32a("main.AppService.SetAudioDevice"),
  setLang: fnv32a("main.AppService.SetLanguage"),
  log: fnv32a("main.AppService.Log"),
  saveFolders: fnv32a("main.LibraryService.SaveFolders"),
  loadFolders: fnv32a("main.LibraryService.LoadFolders"),
  saveFolderIndex: fnv32a("main.LibraryService.SaveFolderIndex"),
  loadFolderIndex: fnv32a("main.LibraryService.LoadFolderIndex"),
  scanFolderDetail: fnv32a("main.LibraryService.ScanFolderDetail"),
  pickFolder: fnv32a("main.LibraryService.PickFolderDialog"),
};
// i18n
let uiLang = (() => {
  let v = localStorage.getItem('orin.lang');
  if (v === 'zh' || v === 'en' || v === 'zh-TW') return v;
  const sys = (navigator.languages && navigator.languages[0] || navigator.language || 'zh').toLowerCase();
  if (sys.startsWith('zh')) return (sys.indexOf('tw') >= 0 || sys.indexOf('hant') >= 0 || sys.indexOf('hk') >= 0) ? 'zh-TW' : 'zh';
  return 'en';
})();
function t(k, v) { let s = (i18n[uiLang] || i18n.zh)[k] ?? i18n.zh[k] ?? k; if (v && typeof v==='object') for (const p in v) s = s.replace(new RegExp('\{'+p+'\}', 'g'), v[p]); return s; }
const translate = t; // 别名：避免在 renderQueue 等作用域内被名为 t 的曲目变量遮蔽
const i18n = {
  zh: {
    tbTitle:'未播放', loading:'正在加载…',
    titleMenu:'菜单', titleMinimize:'最小化', titleMaximize:'最大化', titleClose:'关闭',
    titlePrev:'上一首', titleStop:'停止', titlePlay:'播放', titlePause:'暂停', titleNext:'下一首',
    titleVolume:'音量', titleVolMinus:'减小', titleVolPlus:'增大', titleLoop:'循环模式',
    titleFx:'音效调节', titleFxPanel:'音效调节', titleFxEQ:'图形 EQ 开关', titleFxClose:'关闭',
    fxPresetLabel:'预设', fxReset:'重置',
    knobBass:'低音', knobMid:'中音', knobTreble:'高音', knobSpeed:'速度', knobPitch:'变调',
    miOpenFiles:'打开文件', miOpenFolder:'打开文件夹', miOpenCD:'打开CD',
    miClear:'清空列表', miSettings:'设置', miAbout:'关于',
    modalSettings:'⚙ 设置', setGroupPersonal:'个性化', setGroupPrefs:'偏好', setGroupAudio:'声卡 / 声音',
    setLabelTheme:'主题', optThemeDark:'深色', optThemeLight:'浅色',
    setLabelLang:'语言', optLangZh:'简体中文', optLangZhTW:'繁體中文', optLangEn:'English',
    setLabelCover:'封面风格',
    optCoverStatic:'唱片', optCoverDynamic:'唱机', optCoverCD:'CD', optCoverCassette:'磁带', optCoverClock:'时钟',
    setLabelWave:'频谱样式',
    optWaveWave:'琉璃光柱', optWavePeak:'流星坠雨', optWaveLine:'涟漪波痕',
    optWaveDots:'繁星律动', optWaveBlocks:'霓虹音阶', optWaveLED:'炫彩灯条',
    setLabelLeftW:'左右栏比例', setLabelWinSize:'界面大小', valWinSizeStd:'标准',
    winXXS:'小', winXS:'较小', winS:'标准', winM:'较大', winL:'大', winXL:'超大',
    setLabelAutoPlay:'添加 / 打开后自动播放', setLabelRememberPlay:'记住上次播放状态',
    setLabelCloseTray:'关闭时最小化到系统托盘',
    setLabelDevice:'输出设备', optDeviceDefault:'系统默认输出', setLabelVolume:'系统音量',
    setLabelOutputRate:'输出采样率', optRateNative:'原采样率', setLabelAudioMode:'输出模式', optModeShared:'共享（系统混音）', optModeExclusive:'独占（直通 DAC）', audioModeDegraded:'该设备无法独占输出，已自动降级为共享模式。', setLabelAudioBuffer:'音频缓冲', optBufLow:'100ms 低延迟', optBufStd:'300ms 标准', optBufHigh:'600ms 高容错', setLabelCueEnc:'非 UTF-8 字符编码', optEncAuto:'自动', optEncGB18030:'GB18030（简体中文）', optEncBig5:'Big5（繁体）', optEncShiftJIS:'Shift-JIS（日文）', optEncEUCKR:'EUC-KR（韩文）', optEncWin1251:'Windows-1251（西里尔）', optEncWin1252:'Windows-1252（西欧）',
    tabList:'播放列表', tabLyrics:'歌词', tabAlbums:'专辑', tabFolders:'文件夹',
    tabStats:'播放统计', statsTitle:'播放统计', statsSub:'近 12 个月',
    statsSong:'歌曲', statsArtist:'艺术家', statsAlbum:'专辑', statsChart:'播放趋势', statsChartMonth:'月',
    statsEmpty:'还没有播放记录', statsPlayTimes:'播放 {n} 次',
    placeholderSearch:'搜索歌曲、艺术家、专辑…', noLyrics:'暂无歌词',
    modalAbout:'关于', aboutName:'Orin', aboutVer:'版本 {v}',
    aboutDesc:'简洁、沉浸式的本地音乐播放器，支持 FLAC / APE / WAV / MP3 等格式解码，多种播放界面。',
    modalProps:'详细信息', propsTitle:'标题', propsArtist:'艺术家', propsAlbum:'专辑',
    propsAlbumArtist:'专辑艺术家', propsGenre:'流派', propsTrackNo:'音轨', propsYear:'年份',
    propsDuration:'时长', propsFormat:'格式', propsBitDepth:'位深', propsBitrate:'比特率',
    propsSample:'采样率', propsChannels:'声道', propsSize:'文件大小', propsModTime:'修改时间',
    ctxSetPlaying:'设为正在播放', ctxPlayNext:'下一首播放', ctxExport:'导出播放列表',
    ctxExportMP3:'导出 MP3', ctxRemove:'从列表中移除', ctxReveal:'打开所在文件夹', ctxProps:'详细信息',
    lyrRefresh:'重新获取歌词', lyrCopy:'复制歌词', lyrSave:'下载歌词到本地', grpRemove:'整组从列表中移除', grpSortTrack:'按音轨排序', donutTotalLbl:'累计播放', donutMonthLbl:'本月播放', donutOther:'其他', donutTimes:'次',
    plMenuRename:'重命名', plMenuClear:'清空本列表', plMenuDup:'复制列表', plMenuDelete:'删除列表',
    valWinSizeS:'紧凑', valWinSizeM:'紧凑', valWinSizeStd:'标准', valWinSizeL:'宽松', valWinSizeXL:'更大',
    fxTitle:'音效调节',
    presetCustom:'（自定义）', presetNormal:'普通', presetPop:'流行', presetRock:'摇滚',
    presetJazz:'爵士', presetClassical:'古典', presetElectronic:'电子', presetBass:'重低音',
    presetVocalEnh:'人声增强', presetTrebleBoost:'超高音', presetDance:'舞曲',
    emptyHint1:'将歌曲或文件夹', emptyHint2:'拖入窗口即可播放', emptyHint3:'也支持 CUE · M3U · ZIP · RAR · 7Z',
    listInfoUnit:'首',
    plDefault:'默认列表', plNext:'播放列表', plFav:'我喜爱的', plAlbums:'专辑播放', plFolders:'文件夹播放',
    folderManage:'文件夹管理', folderList:'文件夹列表', folderReload:'重新扫描', folderAdd:'添加文件夹', folderEmpty:'还没有添加文件夹，点击上方“文件夹管理”添加', folderNoMusic:'未找到包含音乐的文件夹', folderNoMatch:'未找到匹配的文件夹', folderFilter:'筛选文件夹', folderSearchPh:'搜索文件夹…', pagerPrev:'上一页', pagerNext:'下一页', pagerPage:'第 {cur} / {total} 页',
    folderRemove:'移除', folderRemoveAll:'移除该文件夹', folderExpand:'展开', folderCollapse:'收起',
    fCtxAddLabel:'添加到播放列表', fCtxNewList:'＋ 新建列表', fCtxNoLists:'（无可用列表）', fCtxEmpty:'该文件夹没有歌曲', fCtxAddedList:'已添加到「{name}」({n} 首)', fCtxNewDone:'已新建列表并添加 {n} 首', fCtxPlay:'播放该文件夹', fCtxRemove:'移除该文件夹', fCtxRemovedRoot:'已移除文件夹「{name}」', fCtxRemovedChild:'已取消勾选「{name}」', fCtxNotFound:'未找到该文件夹',
    modeOff:'顺序播放', modeAll:'列表循环', modeOne:'单曲循环', modeShuffle:'随机播放',
    plAll:'全部列表', plNew:'新建播放列表',
    notifyFavAdd:'我喜爱的列表不能添加歌曲', notifyAlbumAdd:'专辑播放列表不能手动添加歌曲',
    unknownArtist:'未知艺术家', trackRating:'评级', trackFav:'我喜爱的',
    unknownAlbum:'未知专辑', grpCountUnit:'首',
    exportEmpty:'列表为空，无可导出歌曲', exportM3UDone:'已导出 {n} 首歌曲（M3U）', exportFail:'导出失败',
    exportMP3Fail:'导出 MP3 失败', exportMP3Done:'已导出 MP3', exporting:'正在导出',
    exportBatchFail:'批量导出失败', exportBatchDone:'导出完成：{ok} 首成功，{failed} 首失败',
    exportBatchDone2:'已导出 {n} 首 MP3 到', pickDirFail:'选择目录失败', copyBtn:'复制数值', copiedValue:'已复制数值',
    chStereo:'立体声', chMono:'单声道', chCount:'声道',
    switchToCD:'请先切换到 CD 封面效果', cdNotDetected:'未检测到音频CD，请放入光盘后重试',
    cdLoaded:'已加载音频CD，共 {n} 首', readonlyNoClear:'只读列表不能清空',
    grpRemoved:'已移除该专辑分组（{n} 首）', lyrCopied:'歌词已复制到剪贴板',
    copyFail:'复制失败', lyrSaved:'歌词已保存到本地', removedN:'已从列表移除 {n} 首',
    saveFail:'保存失败', lyrLoading:'正在重新获取歌词…', lyrRefreshed:'歌词已更新',
    lyrLoadingBox:'加载歌词…', lyrFetching:'正在获取歌词', lyrNotFound:'未找到歌词（{t}）', lyrFetchFail:'歌词获取失败',
    lyrSrcLibrary:'© 本地歌词库', lyrSrcEmbedded:'© 音频内嵌歌词', lyrSrcFile:'© 本地歌词文件',
    lyrSrcEase:'© 在线歌词 · 网易云', lyrSrcQQ:'© 在线歌词 · QQ 音乐', lyrSrcKugou:'© 在线歌词 · 酷狗', lyrSrcLrclib:'© 在线歌词 · LRCLIB',
  },
  'zh-TW': {
    tbTitle:'未播放', loading:'正在載入…',
    titleMenu:'功能表', titleMinimize:'最小化', titleMaximize:'最大化', titleClose:'關閉',
    titlePrev:'上一首', titleStop:'停止', titlePlay:'播放', titlePause:'暫停', titleNext:'下一首',
    titleVolume:'音量', titleVolMinus:'減小', titleVolPlus:'增大', titleLoop:'循環模式',
    titleFx:'音效調整', titleFxPanel:'音效調整', titleFxEQ:'圖形 EQ 開關', titleFxClose:'關閉',
    fxPresetLabel:'預設', fxReset:'重設',
    knobBass:'低音', knobMid:'中音', knobTreble:'高音', knobSpeed:'速度', knobPitch:'變調',
    miOpenFiles:'開啟檔案', miOpenFolder:'開啟資料夾', miOpenCD:'開啟CD',
    miClear:'清空清單', miSettings:'設定', miAbout:'關於',
    modalSettings:'⚙ 設定', setGroupPersonal:'個人化', setGroupPrefs:'偏好', setGroupAudio:'音效卡 / 聲音',
    setLabelTheme:'主題', optThemeDark:'深色', optThemeLight:'淺色',
    setLabelLang:'語言', optLangZh:'簡體中文', optLangZhTW:'繁體中文', optLangEn:'English',
    setLabelCover:'封面風格',
    optCoverStatic:'黑膠唱片', optCoverDynamic:'唱機', optCoverCD:'CD', optCoverCassette:'卡帶', optCoverClock:'時鐘',
    setLabelWave:'頻譜樣式',
    optWaveWave:'琉璃光柱', optWavePeak:'流星墜雨', optWaveLine:'漣漪波痕',
    optWaveDots:'繁星律動', optWaveBlocks:'霓虹音階', optWaveLED:'炫彩燈條',
    setLabelLeftW:'左右欄比例', setLabelWinSize:'介面大小', valWinSizeStd:'標準',
    winXXS:'小', winXS:'較小', winS:'標準', winM:'較大', winL:'大', winXL:'超大',
    setLabelAutoPlay:'新增 / 開啟後自動播放', setLabelRememberPlay:'記住上次播放狀態',
    setLabelCloseTray:'關閉時最小化到系統托盤',
    setLabelDevice:'輸出裝置', optDeviceDefault:'系統預設輸出', setLabelVolume:'系統音量',
    setLabelOutputRate:'輸出採樣率', optRateNative:'原採樣率', setLabelAudioMode:'輸岀模式', optModeShared:'共享（系統混音）', optModeExclusive:'獨佔（直通 DAC）', audioModeDegraded:'該裝置無法獨佔輸出，已自動降級為共享模式。', setLabelAudioBuffer:'音頻緩衝', optBufLow:'100ms 低延遲', optBufStd:'300ms 標準', optBufHigh:'600ms 高容錯', setLabelCueEnc:'非 UTF-8 字符編碼', optEncAuto:'自動', optEncGB18030:'GB18030（簡體中文）', optEncBig5:'Big5（繁體）', optEncShiftJIS:'Shift-JIS（日文）', optEncEUCKR:'EUC-KR（韓文）', optEncWin1251:'Windows-1251（西里爾）', optEncWin1252:'Windows-1252（西歐）',
    tabList:'播放清單', tabLyrics:'歌詞', tabAlbums:'專輯',
    placeholderSearch:'搜尋歌曲、藝人、專輯…', noLyrics:'暫無歌詞',
    modalAbout:'關於', aboutName:'Orin', aboutVer:'版本 {v}',
    aboutDesc:'簡潔、沉浸式的本機音樂播放器，支援 FLAC / APE / WAV / MP3 等格式解碼，多種播放介面。',
    modalProps:'詳細資訊', propsTitle:'標題', propsArtist:'藝人', propsAlbum:'專輯',
    propsAlbumArtist:'專輯藝人', propsGenre:'類型', propsTrackNo:'音軌', propsYear:'年份',
    propsDuration:'時長', propsFormat:'格式', propsBitDepth:'位元深度', propsBitrate:'位元率',
    propsSample:'取樣率', propsChannels:'聲道', propsSize:'檔案大小', propsModTime:'修改時間',
    ctxSetPlaying:'設為正在播放', ctxPlayNext:'下一首播放', ctxExport:'匯出播放清單',
    ctxExportMP3:'匯出 MP3', ctxRemove:'從清單中移除', ctxReveal:'開啟所在資料夾', ctxProps:'詳細資訊',
    lyrRefresh:'重新獲取歌詞', lyrCopy:'複製歌詞', lyrSave:'下載歌詞到本機', grpRemove:'整組從清單中移除', grpSortTrack:'按音軌排序', donutTotalLbl:'累計播放', donutMonthLbl:'本月播放', donutOther:'其他', donutTimes:'次', statsChartMonth:'月',
    plMenuRename:'重新命名', plMenuClear:'清空本清單', plMenuDup:'複製清單', plMenuDelete:'刪除清單',
    valWinSizeS:'緊湊', valWinSizeM:'緊湊', valWinSizeStd:'標準', valWinSizeL:'寬鬆', valWinSizeXL:'更大',
    fxTitle:'音效調整',
    presetCustom:'（自訂）', presetNormal:'普通', presetPop:'流行', presetRock:'搖滾',
    presetJazz:'爵士', presetClassical:'古典', presetElectronic:'電子', presetBass:'重低音',
    presetVocalEnh:'人聲增強', presetTrebleBoost:'超高音', presetDance:'舞曲',
    emptyHint1:'將歌曲或資料夾', emptyHint2:'拖入視窗即可播放', emptyHint3:'也支援 CUE · M3U · ZIP · RAR · 7Z',
    listInfoUnit:'首',
    plDefault:'預設清單', plNext:'播放清單', plFav:'我喜愛的', plAlbums:'專輯播放', plFolders:'文件夾播放',
    folderManage:'文件夾管理', folderList:'文件夾列表', folderReload:'重新掃描', folderAdd:'新增文件夾', folderEmpty:'尚未新增文件夾，點擊上方「文件夾管理」新增', folderNoMusic:'未找到包含音樂的文件夾', folderNoMatch:'未找到符合的資料夾', folderFilter:'篩選文件夾', folderSearchPh:'搜尋文件夾…', pagerPrev:'上一頁', pagerNext:'下一頁', pagerPage:'第 {cur} / {total} 頁',
    folderRemove:'移除', folderRemoveAll:'移除該文件夾', folderExpand:'展開', folderCollapse:'收起',
    fCtxAddLabel:'加到播放清單', fCtxNewList:'＋ 新增清單', fCtxNoLists:'（無可用清單）', fCtxEmpty:'該文件夾沒有歌曲', fCtxAddedList:'已加到「{name}」({n} 首)', fCtxNewDone:'已新增清單並加入 {n} 首', fCtxPlay:'播放該文件夾', fCtxRemove:'移除該文件夾', fCtxRemovedRoot:'已移除文件夾「{name}」', fCtxRemovedChild:'已取消勾選「{name}」', fCtxNotFound:'找不到該文件夾',
    modeOff:'順序播放', modeAll:'清單循環', modeOne:'單曲循環', modeShuffle:'隨機播放',
    plAll:'全部清單', plNew:'新增播放清單',
    notifyFavAdd:'我喜愛的清單不能新增歌曲', notifyAlbumAdd:'專輯播放清單不能手動新增歌曲',
    unknownArtist:'未知藝人', trackRating:'評級', trackFav:'我喜愛的',
    unknownAlbum:'未知專輯', grpCountUnit:'首',
    exportEmpty:'清單為空，無可匯出歌曲', exportM3UDone:'已匯出 {n} 首歌曲（M3U）', exportFail:'匯出失敗',
    exportMP3Fail:'匯出 MP3 失敗', exportMP3Done:'已匯出 MP3', exporting:'正在匯出',
    exportBatchFail:'批次匯出失敗', exportBatchDone:'匯出完成：{ok} 首成功，{failed} 首失敗',
    exportBatchDone2:'已匯出 {n} 首 MP3 到', pickDirFail:'選擇目錄失敗', copyBtn:'複製數值', copiedValue:'已複製數值',
    chStereo:'立體聲', chMono:'單聲道', chCount:'聲道',
    switchToCD:'請先切換到 CD 封面效果', cdNotDetected:'未偵測到音訊CD，請放入光碟後重試',
    cdLoaded:'已載入音訊CD，共 {n} 首', readonlyNoClear:'唯讀清單不能清空',
    grpRemoved:'已移除該專輯分組（{n} 首）', lyrCopied:'歌詞已複製到剪貼簿',
    copyFail:'複製失敗', lyrSaved:'歌詞已儲存到本機', removedN:'已從清單移除 {n} 首',
    saveFail:'儲存失敗', lyrLoading:'正在重新獲取歌詞…', lyrRefreshed:'歌詞已更新',
    lyrLoadingBox:'載入歌詞…', lyrFetching:'正在取得歌詞', lyrNotFound:'未找到歌詞（{t}）', lyrFetchFail:'歌詞取得失敗',
    lyrSrcLibrary:'© 本機歌詞庫', lyrSrcEmbedded:'© 音訊內嵌歌詞', lyrSrcFile:'© 本機歌詞檔案',
    lyrSrcEase:'© 線上歌詞 · 網易雲', lyrSrcQQ:'© 線上歌詞 · QQ 音樂', lyrSrcKugou:'© 線上歌詞 · 酷狗', lyrSrcLrclib:'© 線上歌詞 · LRCLIB',
  },
  en: {
    tbTitle:'Not Playing', loading:'Loading…',
    titleMenu:'Menu', titleMinimize:'Minimize', titleMaximize:'Maximize', titleClose:'Close',
    titlePrev:'Previous', titleStop:'Stop', titlePlay:'Play', titlePause:'Pause', titleNext:'Next',
    titleVolume:'Volume', titleVolMinus:'Decrease', titleVolPlus:'Increase', titleLoop:'Loop Mode',
    titleFx:'Audio FX', titleFxPanel:'Audio FX', titleFxEQ:'Graphic EQ Toggle', titleFxClose:'Close',
    fxPresetLabel:'Preset', fxReset:'Reset',
    knobBass:'Bass', knobMid:'Mid', knobTreble:'Treble', knobSpeed:'Speed', knobPitch:'Pitch',
    miOpenFiles:'Open Files', miOpenFolder:'Open Folder', miOpenCD:'Open CD',
    miClear:'Clear List', miSettings:'Settings', miAbout:'About',
    modalSettings:'⚙ Settings', setGroupPersonal:'Personalize', setGroupPrefs:'Preferences', setGroupAudio:'Audio',
    setLabelTheme:'Theme', optThemeDark:'Dark', optThemeLight:'Light',
    setLabelLang:'Language', optLangZh:'简体中文', optLangZhTW:'繁體中文', optLangEn:'English',
    setLabelCover:'Cover Style',
    optCoverStatic:'Vinyl', optCoverDynamic:'Turntable', optCoverCD:'CD', optCoverCassette:'Cassette', optCoverClock:'Clock',
    setLabelWave:'Spectrum',
    optWaveWave:'Glow Bars', optWavePeak:'Falling Rain', optWaveLine:'Ripple',
    optWaveDots:'Dots', optWaveBlocks:'Neon Blocks', optWaveLED:'LED',
    setLabelLeftW:'Panel Ratio', setLabelWinSize:'UI Size', valWinSizeStd:'Standard',
    winXXS:'Extra Small', winXS:'Small', winS:'Standard', winM:'Medium', winL:'Large', winXL:'Extra Large',
    setLabelAutoPlay:'Auto-play on load', setLabelRememberPlay:'Remember last position',
    setLabelCloseTray:'Minimize to tray on close',
    setLabelDevice:'Output Device', optDeviceDefault:'System Default', setLabelVolume:'Volume',
    setLabelOutputRate:'Output Sample Rate', optRateNative:'Native', setLabelAudioMode:'Output Mode', optModeShared:'Shared (system mixer)', optModeExclusive:'Exclusive (DAC passthrough)', audioModeDegraded:'This device cannot do exclusive output; fell back to shared mode.', setLabelAudioBuffer:'Audio Buffer', optBufLow:'100ms low-latency', optBufStd:'300ms standard', optBufHigh:'600ms high-tolerance', setLabelCueEnc:'Non-UTF-8 Character Encoding', optEncAuto:'Auto', optEncGB18030:'GB18030 (Simplified Chinese)', optEncBig5:'Big5 (Traditional Chinese)', optEncShiftJIS:'Shift-JIS (Japanese)', optEncEUCKR:'EUC-KR (Korean)', optEncWin1251:'Windows-1251 (Cyrillic)', optEncWin1252:'Windows-1252 (Western European)',
    tabList:'Playlist', tabLyrics:'Lyrics', tabAlbums:'Albums',
    tabStats:'Playback Stats', statsTitle:'Playback Stats', statsSub:'Last 12 months',
    statsSong:'Songs', statsArtist:'Artists', statsAlbum:'Albums', statsChart:'Monthly Plays', statsChartMonth:'',
    statsEmpty:'No playback history yet', statsPlayTimes:'Played {n} times',
    placeholderSearch:'Search songs, artists, albums…', noLyrics:'No lyrics',
    modalAbout:'About', aboutName:'Orin', aboutVer:'Version {v}',
    aboutDesc:'A clean, immersive local music player with FLAC / APE / WAV / MP3 support.',
    modalProps:'Details', propsTitle:'Title', propsArtist:'Artist', propsAlbum:'Album',
    propsAlbumArtist:'Album Artist', propsGenre:'Genre', propsTrackNo:'Track', propsYear:'Year',
    propsDuration:'Duration', propsFormat:'Format', propsBitDepth:'Bit Depth', propsBitrate:'Bitrate',
    propsSample:'Sample Rate', propsChannels:'Channels', propsSize:'File Size', propsModTime:'Modified',
    ctxSetPlaying:'Set as Playing', ctxPlayNext:'Play Next', ctxExport:'Export Playlist',
    ctxExportMP3:'Export MP3', ctxRemove:'Remove from List', ctxReveal:'Open Folder', ctxProps:'Properties',
    lyrRefresh:'Re-fetch Lyrics', lyrCopy:'Copy Lyrics', lyrSave:'Save Lyrics', grpRemove:'Remove Group', grpSortTrack:'Sort by Track', donutTotalLbl:'Total played', donutMonthLbl:'This month', donutOther:'Others', donutTimes:'times',
    plMenuRename:'Rename', plMenuClear:'Clear Playlist', plMenuDup:'Duplicate Playlist', plMenuDelete:'Delete Playlist',
    valWinSizeS:'Compact', valWinSizeM:'Compact', valWinSizeStd:'Standard', valWinSizeL:'Relaxed', valWinSizeXL:'Large',
    fxTitle:'Audio FX',
    presetCustom:'(Custom)', presetNormal:'Normal', presetPop:'Pop', presetRock:'Rock',
    presetJazz:'Jazz', presetClassical:'Classical', presetElectronic:'Electronic', presetBass:'Bass Boost',
    presetVocalEnh:'Vocal Boost', presetTrebleBoost:'Treble Boost', presetDance:'Dance',
    emptyHint1:'Drop songs or folders', emptyHint2:'into the window to play', emptyHint3:'CUE · M3U · ZIP · RAR · 7Z supported',
    listInfoUnit:'tracks',
    plDefault:'Default', plNext:'Playlist', plFav:'Favorites', plAlbums:'Albums', plFolders:'Folder Playback',
    folderManage:'Folder Manager', folderList:'Folder List', folderReload:'Rescan Folders', folderAdd:'Add Folder', folderEmpty:'No folders added yet. Click “Folder Manager” above to add.', folderNoMusic:'No folders containing music found', folderNoMatch:'No matching folders', folderFilter:'Filter folders', folderSearchPh:'Search folders…', pagerPrev:'Prev', pagerNext:'Next', pagerPage:'Page {cur} / {total}',
    folderRemove:'Remove', folderRemoveAll:'Remove this folder', folderExpand:'Expand', folderCollapse:'Collapse',
    fCtxAddLabel:'Add to Playlist', fCtxNewList:'＋ New Playlist', fCtxNoLists:'(No playlists)', fCtxEmpty:'This folder has no tracks', fCtxAddedList:'Added to "{name}" ({n} tracks)', fCtxNewDone:'Created new playlist with {n} tracks', fCtxPlay:'Play this folder', fCtxRemove:'Remove this folder', fCtxRemovedRoot:'Removed folder "{name}"', fCtxRemovedChild:'Unchecked "{name}"', fCtxNotFound:'Folder not found',
    modeOff:'Sequence', modeAll:'Loop All', modeOne:'Loop One', modeShuffle:'Shuffle',
    plAll:'All Lists', plNew:'New Playlist',
    notifyFavAdd:'Cannot add songs to Favorites', notifyAlbumAdd:'Cannot add songs to Albums list',
    unknownArtist:'Unknown Artist', trackRating:'Rating', trackFav:'Favorites',
    unknownAlbum:'Unknown Album', grpCountUnit:'tracks',
    exportEmpty:'The list is empty, nothing to export', exportM3UDone:'Exported {n} tracks (M3U)', exportFail:'Export failed',
    exportMP3Fail:'Export MP3 failed', exportMP3Done:'MP3 exported', exporting:'Exporting',
    exportBatchFail:'Batch export failed', exportBatchDone:'Done: {ok} succeeded, {failed} failed',
    exportBatchDone2:'Exported {n} MP3 files to', pickDirFail:'Failed to choose folder', copyBtn:'Copy value', copiedValue:'Value copied',
    chStereo:'Stereo', chMono:'Mono', chCount:'ch',
    switchToCD:'Please switch to the CD cover style first', cdNotDetected:'No audio CD detected, insert a disc and retry',
    cdLoaded:'Loaded audio CD, {n} tracks', readonlyNoClear:'Read-only list cannot be cleared',
    grpRemoved:'Removed album group ({n} tracks)', lyrCopied:'Lyrics copied to clipboard',
    copyFail:'Copy failed', lyrSaved:'Lyrics saved locally', removedN:'Removed {n} tracks from the list',
    saveFail:'Save failed', lyrLoading:'Re-fetching lyrics…', lyrRefreshed:'Lyrics updated',
    lyrLoadingBox:'Loading lyrics…', lyrFetching:'Getting lyrics', lyrNotFound:'Lyrics not found ({t})', lyrFetchFail:'Failed to get lyrics',
    lyrSrcLibrary:'© Local lyrics library', lyrSrcEmbedded:'© Embedded lyrics', lyrSrcFile:'© Local lyrics file',
    lyrSrcEase:'© Online lyrics · NetEase', lyrSrcQQ:'© Online lyrics · QQ Music', lyrSrcKugou:'© Online lyrics · Kugou', lyrSrcLrclib:'© Online lyrics · LRCLIB',
  },
};
function applyLocale() {
  document.querySelectorAll('[data-i18n]').forEach(e => { const tr = t(e.getAttribute('data-i18n')); if (!tr) return; if (e.querySelector('*')) { let tn=null; for(const n of e.childNodes){ if(n.nodeType===3 && n.textContent.trim()){tn=n;break;} } if(tn) tn.textContent=tr; else e.appendChild(document.createTextNode(tr)); } else e.textContent=tr; });
  document.querySelectorAll('[data-i18n-title]').forEach(e => { const tr = t(e.getAttribute('data-i18n-title')); if (tr) e.setAttribute('title', tr); });
  document.querySelectorAll('[data-i18n-placeholder]').forEach(e => { const tr = t(e.getAttribute('data-i18n-placeholder')); if (tr) e.setAttribute('placeholder', tr); });
  // Refresh custom-enhanced selects (native <option> text changed, manually rebuild DOM)
  document.querySelectorAll('.cdrop').forEach(wrap => {
    const sel = wrap.querySelector('select.cdrop-native');
    const btnText = wrap.querySelector('.cdrop-text');
    const list = wrap.querySelector('.cdrop-list');
    if (!sel || !btnText || !list) return;
    // Button text = current selected option's updated text
    const cur = sel.options[sel.selectedIndex];
    btnText.textContent = cur ? cur.textContent : '';
    // Rebuild option items from native options (which t() already updated)
    list.innerHTML = '';
    Array.from(sel.options).forEach(opt => {
      const item = document.createElement('div');
      item.className = 'cdrop-item' + (opt.value === sel.value ? ' active' : '');
      item.textContent = opt.textContent;
      item.dataset.value = opt.value;
      list.appendChild(item);
    });
  });
  // 刷新播放列表标签显示名（特殊/虚拟列表随语言切换）
  document.querySelectorAll('.pl-tab-name').forEach(el => {
    const tab = el.closest('.pl-tab');
    if (tab && tab.dataset.id) {
      const p = playlists.find(x => x.id === tab.dataset.id);
      if (p) el.textContent = plDisplayName(p);
    }
  });
  const _more = document.querySelector('.pl-more'); if (_more) _more.title = t("plAll");
  const _add = document.querySelector('.pl-add'); if (_add) _add.title = t("plNew");
  // 界面大小档位名称随语言切换刷新（setWinVal 为显式赋值，不走 data-i18n）
  const _ws = document.getElementById("setWinSize");
  if (_ws) {
    const sz = Object.keys(WIN_VALS).find(k => WIN_VALS[k] === +_ws.value) || "small";
    const vEl = document.getElementById("setWinVal");
    if (vEl) vEl.textContent = winSizeName(sz);
  }
  if (typeof applyPlayMode === "function") applyPlayMode();
  applyPlayBtn();
}

// 播放/暂停按钮提示随状态与语言切换（播放时提示“暂停”，暂停/停止时提示“播放”）
function applyPlayBtn() {
  const btn = document.getElementById("btnPlay");
  if (!btn) return;
  btn.title = playing ? t("titlePause") : t("titlePlay");
}

// ===== 工具函数 =====
// jsLog：静默上报前端异常到 orin-crash.log（经 Go AppService.Log），便于日后定位闪退/假死。
// 不写 localStorage、不改界面；仅排障用，出错不影响主流程。
function jsLog(msg) {
  try {
    if (typeof Call !== "undefined" && Call && MID.log) Call.ByID(MID.log, "[JS] " + msg).catch(() => {});
  } catch (_) {}
}
// 全局未捕获错误/异常也写入日志，便于定位假死前的最后异常。
window.addEventListener("error", (e) => jsLog("uncaught: " + (e && e.message) + " @ " + (e && e.filename || "") + ":" + (e && e.lineno || "")));
window.addEventListener("unhandledrejection", (e) => jsLog("unhandledrejection: " + (e && e.reason && e.reason.message ? e.reason.message : String(e && e.reason))));
function fmtTime(s) {
  s = Math.round(s || 0);
  const m = Math.floor(s / 60), sec = s % 60;
  return m + ":" + String(sec).padStart(2, "0");
}
// fmtSampleRate 把采样率格式化成人读的字符串。DSD 原生速率（例如 DSD256 = 11.2896 MHz）
// 超过 1 MHz 时用 MHz 单位，保留到去掉末尾 0 的最小精度（与 foobar 显示一致）。
function fmtSampleRate(sr) {
  if (!sr) return "";
  if (sr >= 1000000) {
    // MHz：四舍五入到 4 位小数后去掉末尾 0（保留至少 1 位）
    let mhz = (Math.round(sr / 100) / 10000).toFixed(4);
    mhz = mhz.replace(/\.?0+$/, "");
    return mhz + " MHz";
  }
  if (sr >= 1000) {
    return (Math.round(sr / 100) / 10) + " kHz";
  }
  return sr + " Hz";
}
function escapeHtml(s) {
  return String(s == null ? "" : s).replace(/[&<>"']/g, c => (
    { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]
  ));
}
function mediaURL(t) {
  // 原生格式用 /media 全片 + Range 定位；转码格式（APE/AAC 等）用 off=<秒> 让 ffmpeg 从片段起点转码
  let u = "/media?f=" + encodeURIComponent(t.path);
  if (t.cueOffset && t.cueOffset > 0) u += "&off=" + Math.round(t.cueOffset);
  return u;
}
// 与 Go media.go 一致：这些格式由 webview 原生解码（全片 + Range 定位）
function isNativeAudio(t) {
  const ext = String(t.path).toLowerCase().replace(/^.*\./, "");
  return ["mp3", "mp2", "wav", "aiff", "aif", "flac", "ogg", "opus"].includes(ext);
}
// 是否为“转码 + 片段起点”流（CUE 且非原生格式，ffmpeg 已从 off 秒开始）
function isOffStream(t) {
  return !!(t.cueOffset && t.cueOffset > 0 && !isNativeAudio(t));
}
function setCSSVar(name, rgb) {
  document.documentElement.style.setProperty(name, rgb || "255, 255, 255");
}
// 统一设置动态主题色：accent/accent2（氛围、渐变、光晕）+ 按钮文字对比色 on-accent。
// on-accent 依据主题色亮度选择：亮色背景用深色文字、暗色背景用白色文字，
// 从而让"完成"按钮、开关、滑块等以 accent 为背景的控件在任何封面主题下都清晰可读。
function applyTheme(c1, c2) {
  lastThemeRaw = [c1, c2]; // 保存原始封面色，切换深浅主题时按新模式重算
  // 黑胶唱盘/封面光晕专用色：始终用压暗前的原始封面色，保证浅色主题下依然能"照亮"黑色唱盘；
  // 浅色主题透明度提高到 .55（白底上 .4 偏弱），深色保持 .4
  setCSSVar("--disc-glow", "rgba(" + c1 + ", " + (document.body.classList.contains("light") ? ".55" : ".4") + ")");
  // 磁带四孔：取压暗前的原始封面色加深 55%（孔洞嵌在黑壳上的暗色主题色）
  setCSSVar("--cas-hole", c1.split(",").map(v => Math.round((document.body.classList.contains("light") ? 255*0.7+ +v*0.3 : +v*0.45))).join(", "));
  // 磁带视窗中央辉光：封面主色压暗（封面取色偏亮，压暗成两卷之间的柔和光）
  setCSSVar("--cas-tape-gap", c1.split(",").map(v => Math.round((document.body.classList.contains("light") ? 255*0.76+ +v*0.24 : Math.max(50, +v*0.6)))).join(", "));
  // 浅色模式：主题色压暗保证白底可见；近白色（无封面默认）直接换深灰
  if (document.body.classList.contains("light")) { c1 = adjustForLight(c1); c2 = adjustForLight(c2); }
  col1 = c1; col2 = c2; // 频谱画布同步使用调整后的颜色
  setCSSVar("--accent", c1);
  setCSSVar("--accent2", c2);
  setCSSVar("--glow", "rgba(" + c1 + ", .4)");
  setCSSVar("--line-accent", "rgba(" + c1 + ", .3)");
  setCSSVar("--line-glow", "rgba(" + c1 + ", .3)");
  // 文件夹卡片取色：与歌曲列表一致，封面取色存在就沿用（暂停/停止不回落）；
  // 仅当取色退化为白（无封面）时才回到默认灰。
  // 卡片是大面积色块，比主题色压得更暗（原始取色 ×0.68），
  // 否则暖色（红/橙）封面会让整片文件夹列表发红
  const rp = lastThemeRaw[0].split(",").map((v) => parseInt(v, 10) || 0);
  const rlum = 0.299 * rp[0] + 0.587 * rp[1] + 0.114 * rp[2];
  const hasCoverTint = rlum <= 240;
  let folderAccent = c1;
  if (hasCoverTint) {
    folderAccent = rp.map((v) => Math.round(v * 0.68)).join(", ");
  }
  document.body.classList.toggle("cover-tinted", hasCoverTint);
  setCSSVar("--folder-accent", hasCoverTint ? folderAccent : "150, 152, 160");
  const p = c1.split(",");
  const lum = 0.299 * +p[0] + 0.587 * +p[1] + 0.114 * +p[2];
  setCSSVar("--on-accent", lum > 170 ? "20, 20, 26" : "250, 250, 250");
}

// ===== 界面主题（深色 / 浅色） =====
let lastThemeRaw = null; // 最近一次封面取色原始值
let uiTheme = localStorage.getItem("orin.theme") || "dark"; // dark|light
// 浅色模式下的主题色变换：保持色相、整体压暗；过亮的颜色（含无封面的默认白）换成深灰
function adjustForLight(c) {
  const p = (c || "255,255,255").split(",").map((x) => parseInt(x, 10) || 0);
  const lum = 0.299 * p[0] + 0.587 * p[1] + 0.114 * p[2];
  if (lum > 200) return "70, 70, 80";
  return p.map((v) => Math.round(v * 0.68)).join(", ");
}
// 默认封面随主题区分：深色 orin-b.jpg / 浅色 orin-w.jpg
let coverIsDefault = true; // 当前封面区是否正显示默认占位图（主题切换时只换占位图，不动歌曲封面）
function defaultCover() { return uiTheme === "light" ? "/orin-w.jpg" : "/orin-b.jpg"; }
function applyUIMode(theme) {
  uiTheme = theme === "light" ? "light" : "dark";
  document.body.classList.toggle("light", uiTheme === "light");
  try { localStorage.setItem("orin.theme", uiTheme); } catch (_) {}
  // 按新模式重算主题色（从原始封面色出发，避免二次压暗）
  if (lastThemeRaw) applyTheme(lastThemeRaw[0], lastThemeRaw[1]);
  // 当前显示的是默认占位封面时，随主题同步换图
  if (coverIsDefault) {
    const img = document.getElementById("coverImg");
    if (img) img.src = defaultCover();
  }
}
applyUIMode(uiTheme); // 立即应用，避免启动时先深后浅的闪烁

// ===== 唱片封面样式（唱片 / 唱机 / CD） =====
let coverStyle = localStorage.getItem("orin.coverStyle") || "static"; // static|dynamic|cd|cassette
// 输出采样率：0=原采样率（不重采样）；44100/48000/96000/192000=固定重采样
let outputSampleRate = parseInt(localStorage.getItem("orin.outputSampleRate") || "0", 10) || 0;
let audioBufferMs = parseInt(localStorage.getItem("orin.audioBufferMs") || "300", 10) || 300;
let cueLrcEncoding = localStorage.getItem("orin.cueLrcEncoding") || "auto";
// dyn 的 DOM 引用与状态必须声明在 applyCoverStyle 首次调用之前：
// 启动时若保存的是"唱机"，applyCoverStyle 会立即触发 dynReset()，
// 若这些声明在其后，会 TDZ 崩溃（Cannot access before initialization），整个前端随之假死。
const dynVinyl = document.querySelector(".cover-vinyl");
const dynHole = document.querySelector(".cover-hole");
let dynAngle = 0, dynPrev = 0, dynRaf = 0;

// ===== 时钟封面样式（clock） =====
// 表盘面用封面图（cover-hole 铺满），canvas 在封面上叠加：60 根频谱刻度柱（取 lastWave 左侧 60 个，
// 去掉最后 4 个高音）+ 时分秒针 + 中央轮毂。刻度柱播放时随频谱向上“跳动”。
// 刻度取封面色（col1）；浅色主题下刻度改用黑色（封面色在白底上对比度不足）。
const clockCvs = document.getElementById("clockCanvas");
const clockCtx = clockCvs ? clockCvs.getContext("2d") : null;
let clockSize = 0;                 // 画布边长（CSS 像素），下拉最大化时刷新
function clockResize() {
  if (!clockCvs) return;
  const parent = clockCvs.parentElement.clientWidth || 360;
  clockCvs.width = clockCvs.height = Math.round(parent * 2); // 2x 高清
  clockCvs.style.width = clockCvs.style.height = parent + "px";
  clockSize = parent;
}
function clockTick() {
  // 每帧都先重排 rAF：即使某帧绘制抛错，循环也永不终止，后续帧自动恢复（避免表盘永久空白）
  requestAnimationFrame(clockTick);
  if (!clockCtx || !document.body.classList.contains("clock-cover")) { return; }
  try {
    if (clockSize <= 0) { clockResize(); }
    drawClockFace(Date.now());
  } catch (e) { /* 单帧失败忽略，下一帧重试 */ }
}
function drawClockFace(ts) {
  const S = clockSize, cx = S / 2, cy = S / 2;
  const dpr = 2;
  const R = S * 0.5;
  const ctx = clockCtx;
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, S, S);
  const light = document.body.classList.contains("light");
  const accent = light ? "20,20,26" : (col1 || "255,255,255");
  const accentSoft = light ? "12,12,16" : (col2 || accent);
  // 外发光颜色：浅色主题用白色光晕衬托深色刻度/指针（夜光感），深色主题用封面色光晕
  const glow = light ? "255,255,255" : accent;
  const handMain = light ? "50,50,60" : "255,255,255";
  const secColor = light ? "200,60,70" : "255,90,105";
  const N = 60;
  const playing = document.body.classList.contains("playing");
  const hasWave = Array.isArray(lastWave) && lastWave.length >= 64;
  const tSec = (function () { const now = new Date(); return now.getHours() * 3600 + now.getMinutes() * 60 + now.getSeconds() + now.getMilliseconds() / 1000; })();
  const secAng = (tSec % 60) * 6;
  const minAng = ((tSec / 60) % 60) * 6;
  const hrAng = ((tSec / 3600) % 12) * 30; // tSec/3600 已含分钟小数，不可再叠加一次分针比例
  // minute ticks driven by spectrum (left 60 of lastWave; right 4 treble bars dropped)
  // idle: fixed short ticks (0.045R); playing: extend inward with v, clear amplitude
  const rTickOut = R * 0.93; // 收进，不贴边
  const baseLen = R * 0.045;
  for (let i = 0; i < N; i++) {
    let v = 0;
    if (playing) {
      if (hasWave) v = Math.min(1, Math.max(0, Number(lastWave[i]) || 0));
      else v = 0.4 + 0.45 * Math.abs(Math.sin(i * 0.9 + ts * 0.01));
    }
    const major = (i % 5 === 0);
    const len = baseLen * (major ? 1.35 : 1) + (playing ? Math.pow(v, 0.7) * R * 0.12 : 0);
    const theta = (-90 + i * 6) * Math.PI / 180;
    const x0 = cx + Math.cos(theta) * rTickOut;
    const y0 = cy + Math.sin(theta) * rTickOut;
    const x1 = cx + Math.cos(theta) * (rTickOut - len);
    const y1 = cy + Math.sin(theta) * (rTickOut - len);
    // 刻度透明度：浅色主题更实更清晰(0.95)，深色主题保留频谱跳动幅度
    const tickAlpha = light ? 0.95 + v * 0.05 : 0.55 + v * 0.4;
    ctx.strokeStyle = "rgba(" + accent + "," + tickAlpha + ")";
    ctx.lineWidth = major ? 4.2 : 2.6; // 大/小刻度都加粗
    ctx.lineCap = "round";
    ctx.shadowColor = "rgba(" + glow + ",.45)";
    ctx.shadowBlur = playing && v > 0.02 ? 5 : 2.5;
    ctx.beginPath();
    ctx.moveTo(x0, y0);
    ctx.lineTo(x1, y1);
    ctx.stroke();
    ctx.shadowBlur = 0;
  }
  // hour numerals 1-12 (accent color, glowing)
  ctx.textAlign = "center";
  ctx.textBaseline = "middle";
  const numR = R * 0.72;
  ctx.font = "600 " + Math.round(R * 0.16) + "px 'Segoe UI','Microsoft YaHei',sans-serif";
  for (let n = 1; n <= 12; n++) {
    const a = (-90 + n * 30) * Math.PI / 180;
    const nx = cx + Math.cos(a) * numR;
    const ny = cy + Math.sin(a) * numR;
    ctx.shadowColor = "rgba(" + glow + ",.9)";
    ctx.shadowBlur = 10;
    ctx.fillStyle = "rgba(" + accent + "," + (light ? 0.95 : 0.55) + ")";
    ctx.fillText(String(n), nx, ny);
    ctx.shadowBlur = 0;
  }
  // 华贵典雅指针：全部取封面色，剑形流线轮廓+中央金属高光，秒针细长带尾垂圆点
  drawHand(hrAng, R * 0.56, R * 0.076, accent, false);
  drawHand(minAng, R * 0.68, R * 0.054, accent, false);
  drawHand(secAng, R * 0.80, R * 0.016, accent, true);
  // center cap (accent gradient)
  ctx.shadowColor = "rgba(" + glow + ",.9)";
  ctx.shadowBlur = 12;
  const hubGrad = ctx.createRadialGradient(cx - R * 0.02, cy - R * 0.02, 1, cx, cy, R * 0.07);
  hubGrad.addColorStop(0, "#ffffff");
  hubGrad.addColorStop(0.55, "rgba(" + accent + ",1)");
  hubGrad.addColorStop(1, "rgba(" + accentSoft + ",1)");
  ctx.fillStyle = hubGrad;
  ctx.beginPath(); ctx.arc(cx, cy, R * 0.065, 0, Math.PI * 2); ctx.fill();
  ctx.shadowBlur = 0;
  ctx.fillStyle = "rgba(255,255,255,.95)";
  ctx.beginPath(); ctx.arc(cx, cy, R * 0.022, 0, Math.PI * 2); ctx.fill();
}
// 华贵剑形指针：全部取封面色，流线纺锤轮廓+中央金属高光；秒针细长带尾垂圆点
function drawHand(angDeg, len, wRh, color, isSecond, color2) {
  const S = clockSize, cx = S / 2, cy = S / 2;
  const lightHand = document.body.classList.contains("light");
  const glowColor = lightHand ? "255,255,255" : color; // 外发光：浅色用白、深色用封面色
  const dim = lightHand ? 1 : 0.72; // 深色主题下三指针整体降透明度，避免纯白封面色时指针过刺眼
  const a = (angDeg - 90) * Math.PI / 180;
  const cos = Math.cos(a), sin = Math.sin(a);
  const perpX = -sin, perpY = cos;
  const w = wRh;
  const tipHalf = w * 0.12; // 针尖钝头半宽：不再收成一点，避免尖端过细看不清
  const waist = w * 0.30;   // 针身中部半宽：向尖端渐收而非陡然变尖
  const ctx = clockCtx;
  const tipX = cx + cos * len, tipY = cy + sin * len;
  if (isSecond) {
    // 细长秒针 + 尾垂圆点（配重）
    const tailLen = len * 0.26;
    const tailX = cx - cos * tailLen, tailY = cy - sin * tailLen;
    ctx.save();
    ctx.strokeStyle = "rgba(" + color + "," + (0.95 * dim).toFixed(2) + ")";
    ctx.lineWidth = w;
    ctx.lineCap = "round";
    ctx.shadowColor = "rgba(" + glowColor + ",.9)";
    ctx.shadowBlur = 10;
    ctx.beginPath(); ctx.moveTo(tailX, tailY); ctx.lineTo(tipX, tipY); ctx.stroke();
    ctx.shadowBlur = 0;
    ctx.fillStyle = "rgba(" + color + "," + (1 * dim).toFixed(2) + ")";
    ctx.beginPath(); ctx.arc(tailX, tailY, w * 2.2, 0, Math.PI * 2); ctx.fill();
    ctx.restore();
    return;
  }
  // ---- 华贵剑形（时针/分针）----
  const backLen = len * 0.20;
  const tailX = cx - cos * backLen, tailY = cy - sin * backLen;
  const midLen = len * 0.55;
  const rootX = cx + cos * len * 0.16, rootY = cy + sin * len * 0.16;
  ctx.save();
  // 封面色与光柱同源渐变：中央用提亮封面色(color2)，两侧用主色(color)，与玻璃光柱 col1→col2 一致
  const colorHi = color2 || color;
  const grad = ctx.createLinearGradient(cx - perpX * w, cy - perpY * w, cx + perpX * w, cy + perpY * w);
  grad.addColorStop(0, "rgba(" + color + "," + (0.62 * dim).toFixed(2) + ")");
  grad.addColorStop(0.28, "rgba(" + colorHi + "," + (1 * dim).toFixed(2) + ")");
  grad.addColorStop(0.72, "rgba(" + colorHi + "," + (0.95 * dim).toFixed(2) + ")");
  grad.addColorStop(1, "rgba(" + color + "," + (0.58 * dim).toFixed(2) + ")");
  ctx.shadowColor = "rgba(" + glowColor + ",.85)";
  ctx.shadowBlur = 14;
  ctx.beginPath();
  // 钝头针尖 -> 沿一侧经中部渐宽至根部最宽处 -> 尾端收拢
  ctx.moveTo(tipX + perpX * tipHalf, tipY + perpY * tipHalf);
  ctx.quadraticCurveTo(cx + cos * midLen + perpX * waist, cy + sin * midLen + perpY * waist, rootX + perpX * w * 0.92, rootY + perpY * w * 0.92);
  ctx.quadraticCurveTo(tailX + perpX * w * 0.6, tailY + perpY * w * 0.6, tailX + perpX * w * 0.2, tailY + perpY * w * 0.2);
  ctx.quadraticCurveTo(tailX, tailY, tailX - perpX * w * 0.2, tailY - perpY * w * 0.2);
  ctx.quadraticCurveTo(tailX - perpX * w * 0.6, tailY - perpY * w * 0.6, rootX - perpX * w * 0.92, rootY - perpY * w * 0.92);
  ctx.quadraticCurveTo(cx - cos * midLen - perpX * waist, cy - sin * midLen - perpY * waist, tipX - perpX * tipHalf, tipY - perpY * tipHalf);
  ctx.quadraticCurveTo(tipX, tipY, tipX + perpX * tipHalf, tipY + perpY * tipHalf); // 圆钝收口
  ctx.closePath();
  ctx.fillStyle = grad;
  ctx.fill();
  // 中央高光（柔和光泽）：从真正的尾部一直延伸到接近针尖，整体为弱柔高一贯延伸
  const glLen = len * 0.90;                     // 高光长度，覆盖整个针身
  const gx1 = cx - cos * backLen;               // 尾部起点（cx 反方向）
  const gy1 = cy - sin * backLen;
  const gx2 = cx + cos * glLen;                 // 近尖端终点
  const gy2 = cy + sin * glLen;
  const gloss = ctx.createLinearGradient(gx1, gy1, gx2, gy2);
  gloss.addColorStop(0, "rgba(255,255,255,.35)");  // 尾部可见微弱高光
  gloss.addColorStop(0.4, "rgba(255,255,255,.50)"); // 中段最亮
  gloss.addColorStop(0.85, "rgba(255,255,255,.35)");
  gloss.addColorStop(1, "rgba(255,255,255,0)");   // 尖端羽化
  ctx.save();
  ctx.strokeStyle = gloss;
  ctx.lineWidth = Math.max(1.2, w * 0.30);
  ctx.lineCap = "round";
  ctx.shadowColor = "rgba(255,255,255,.6)";
  ctx.shadowBlur = 6;                       // 柔光，去掉生硬边缘
  ctx.beginPath();
  ctx.moveTo(gx1, gy1);
  ctx.lineTo(gx2, gy2);
  ctx.stroke();
  ctx.restore();
  ctx.restore();
}function applyCoverStyle(mode) {
  const prev = coverStyle;
  if (mode !== "dynamic" && mode !== "cd" && mode !== "cassette" && mode !== "clock") mode = "static";
  coverStyle = mode;
  document.body.classList.toggle("dynamic-cover", coverStyle === "dynamic");
  document.body.classList.toggle("cd-cover", coverStyle === "cd");
  document.body.classList.toggle("cassette-cover", coverStyle === "cassette");
  document.body.classList.toggle("clock-cover", coverStyle === "clock");
  clockResize(); // 时钟模式始终校验尺寸；非时钟模式仅停止循环（内部判定）
  // 离开 CD 模式时，清除调整面板注入的内联定位，避免影响其它模式
  if (mode !== "cd") {
    const h = document.querySelector(".cover-hole");
    if (h) { h.style.left = ""; h.style.right = ""; h.style.top = ""; h.style.bottom = ""; }
    const p = document.getElementById("coverAdjPanel");
    if (p) p.classList.add("hidden");
  }
  // 从动态/磁带切回其它模式时，清除 JS 注入的旋转变换与轮子角度，恢复原始状态
  if (prev === "dynamic" || prev === "cassette") dynReset();
  try { localStorage.setItem("orin.coverStyle", coverStyle); } catch (_) {}
}
applyCoverStyle(coverStyle); // 立即应用
// 时钟封面：加载即启动绘制循环，不依赖 init 后期流程，确保表盘立即有内容
requestAnimationFrame(clockTick);
if (clockCtx && document.body.classList.contains('clock-cover')) {
  requestAnimationFrame(() => { clockResize(); drawClockFace(Date.now()); });
}

// ===== CD 封面可视化调整面板（仅 CD 模式；拖滑块实时预览） =====
const adjPanel = document.getElementById("coverAdjPanel");
const adjBtn = document.getElementById("btnCoverAdj");
const adjClose = document.getElementById("coverAdjClose");
const adjReset = document.getElementById("adjReset");
const adjCopy = document.getElementById("adjCopy");
const cdHole = document.querySelector(".cover-hole");
// 滑块 id -> [数值显示 id, CSS 属性]
const adjDefs = [
  ["adjL", "adjLV", "left"],
  ["adjR", "adjRV", "right"],
  ["adjT", "adjTV", "top"],
  ["adjB", "adjBV", "bottom"],
];
function cdApply() {
  if (!cdHole) return;
  let s = "";
  for (const [id, vid, prop] of adjDefs) {
    const v = parseFloat(document.getElementById(id).value).toFixed(1);
    s += prop + ":" + v + "%";
    cdHole.style[prop] = v + "%";
    const lv = document.getElementById(vid);
    if (lv) lv.textContent = v + "%";
  }
  return s;
}
if (adjBtn) adjBtn.addEventListener("click", () => {
  if (!adjPanel || coverStyle !== "cd") { notify(t('switchToCD')); return; }
  adjPanel.classList.remove("hidden");
  cdApply();
});
if (adjClose) adjClose.addEventListener("click", () => { if (adjPanel) adjPanel.classList.add("hidden"); });
if (adjReset) adjReset.addEventListener("click", () => {
  const vals = [22, 14, 19, 18.8];
  adjDefs.forEach((d, i) => { document.getElementById(d[0]).value = vals[i]; });
  cdApply();
});
if (adjCopy) adjCopy.addEventListener("click", () => {
  const vals = adjDefs.map(d => parseFloat(document.getElementById(d[0]).value));
  const css = `left:${vals[0]}%; right:${vals[1]}%; top:${vals[2]}%; bottom:${vals[3]}%;`;
  (navigator.clipboard && navigator.clipboard.writeText)
    ? navigator.clipboard.writeText(css).then(() => notify(t('copiedValue') + "：" + css), () => fallbackCopy(css) && notify(t('copiedValue')))
    : (fallbackCopy(css) && notify(t('copiedValue')));
});
for (const [id] of adjDefs) {
  const el = document.getElementById(id);
  if (el) el.addEventListener("input", cdApply);
}

// ===== 动态唱片封面旋转控制 =====
// 动态模式下播放时黑胶+圆形封面缓慢匀速旋转；暂停时停在当前角度（transform 保留）；
// 按停止时才归零并清除变换（恢复原始状态）。
// （dynVinyl/dynHole/dynRaf 声明已前移到 applyCoverStyle 之前，见"唱片封面样式"节）
function dynSet(angle) {
  // 黑胶+圆形封面只在唱机模式下旋转；磁带模式的标签区也复用 .cover-hole，
  // 若无条件写入会把磁带封面一起转（曾实际发生），故限定 dynamic。
  if (coverStyle === "dynamic") {
    if (dynVinyl) dynVinyl.style.transform = "scale(1) rotate(" + angle + "deg)";
    if (dynHole) dynHole.style.transform = "rotate(" + angle + "deg)";
  }
  // 磁带模式：轮子转角经 CSS 变量下发，.cas-reel 消费
  document.body.style.setProperty("--cas-angle", angle.toFixed(2) + "deg");
}
function dynStart() {
  if ((coverStyle !== "dynamic" && coverStyle !== "cassette") || dynRaf) return;
  dynPrev = 0;
  const step = (ts) => {
    if ((coverStyle !== "dynamic" && coverStyle !== "cassette") || !document.body.classList.contains("playing")) { dynRaf = 0; return; }
    // 磁带轮子 5s 一圈逆时针（真实磁带放音时双轮均逆时针，与黑胶顺时针相反）；
    // 轮径小，视觉上比黑胶 16s 略快才像真实走带
    const speed = (coverStyle === "cassette" ? -360 / 5000 : 360 / 16000);
    if (dynPrev) dynAngle = ((dynAngle + (ts - dynPrev) * speed) % 360 + 360) % 360;
    dynPrev = ts;
    dynSet(dynAngle);
    dynRaf = requestAnimationFrame(step);
  };
  dynRaf = requestAnimationFrame(step);
}
function dynStop() {
  if (dynRaf) { cancelAnimationFrame(dynRaf); dynRaf = 0; }
  dynPrev = 0;
}
function dynReset() {
  dynStop();
  dynAngle = 0;
  if (dynVinyl) dynVinyl.style.transform = "";
  if (dynHole) dynHole.style.transform = "";
  document.body.style.removeProperty("--cas-angle"); // 磁带轮子归零
}

// ===== 动态环境色：从封面提取主色调 =====
// 确定性伪随机（同 seed 光斑位置固定，避免每次重排闪烁）
function hashCode(str) {
  let h = 0;
  for (let i = 0; i < str.length; i++) h = (h * 31 + str.charCodeAt(i)) | 0;
  return (h >>> 0) || 1;
}
function seededRand(seed) {
  let s = seed >>> 0;
  return function () {
    s = (s * 1664525 + 1013904223) >>> 0;
    return s / 4294967296;
  };
}
// 生成多个不规则、若隐若现的封面色光斑，让颜色在背景里蔓延
function ambientBackground(c1, c2) {
  // 种子混入每次自增的 epoch：同一封面每次播放也会得到不同的布局
  ambientEpoch = (ambientEpoch + 1) >>> 0;
  const rand = seededRand((hashCode(c1 + "|" + c2) + ambientEpoch * 2654435761) >>> 0);
  const a = c1.split(","), b = c2.split(",");
  const r1 = +a[0], g1 = +a[1], bl1 = +a[2];
  const r2 = +b[0], g2 = +b[1], bl2 = +b[2];
  const stops = [];
  const N = 10 + Math.floor(rand() * 7); // 光斑数量 10~16 随机，每次不一样
  for (let i = 0; i < N; i++) {
    // 光斑往左右两侧打，避开中间面板接缝（44%..56% 中缝尽量少打）
    const side = rand();
    let x;
    if (side < 0.47) x = 6 + rand() * 38;          // 左半区
    else if (side < 0.94) x = 56 + rand() * 38;    // 右半区
    else x = 42 + rand() * 16;                     // 极少落在中缝附近
    const y = 16 + rand() * 68;                    // 纵向分散整屏
    const size = 15 + rand() * 16;      // 光斑更小更细碎
    const use2 = rand() > 0.5;
    const cr = use2 ? r2 : r1, cg = use2 ? g2 : g1, cb = use2 ? bl2 : bl1;
    // 随机混合一些中间色，色彩更丰富
    const mix = 0.4 + rand() * 0.6;
    const mr = Math.round(cr * mix + r1 * (1 - mix));
    const mg = Math.round(cg * mix + g1 * (1 - mix));
    const mb = Math.round(cb * mix + bl1 * (1 - mix));
    const alpha = (IS_MAC ? 0.05 + rand() * 0.10 : 0.08 + rand() * 0.14).toFixed(2); // 小光斑略提透明度保证可见
    // macOS 关闭了 CSS 高斯模糊（见 style.css），改用更长的渐变衰减避免出现硬边光斑
    const fade = IS_MAC ? 100 : 62;
    stops.push("radial-gradient(" + size + "% " + size + "% at " + x + "% " + y + "%, rgba(" +
      mr + "," + mg + "," + mb + "," + alpha + "), transparent " + fade + "%)");
  }
  return stops.join(",");
}
function extractColors(imgEl) {
  if (!imgEl) {
    const c1 = "255, 255, 255", c2 = "255, 255, 255";
    col1 = c1; col2 = c2;
    applyTheme(c1, c2);
    document.querySelector(".ambient-bg").style.background = ambientBackground(c1, c2);
    return;
  }
  const c = document.createElement("canvas");
  const size = 120;
  c.width = c.height = size;
  const ctx = c.getContext("2d");
  ctx.drawImage(imgEl, 0, 0, size, size);
  let data;
  try { data = ctx.getImageData(0, 0, size, size).data; } catch (e) { return; }
  let r = 0, g = 0, b = 0, n = 0;
  for (let i = 0; i < data.length; i += 4) {
    const R = data[i], G = data[i + 1], B = data[i + 2];
    const max = Math.max(R, G, B), min = Math.min(R, G, B);
    if (max - min < 25) continue;      // skip gray
    if (max < 40) continue;            // skip near black
    r += R; g += G; b += B; n++;
  }
  if (n === 0) {
    r = 255; g = 255; b = 255;
  } else {
    r = Math.round(r / n); g = Math.round(g / n); b = Math.round(b / n);
    // 提高饱和度与亮度使之更炫
    const mx = Math.max(r, g, b);
    const f = 240 / Math.max(120, mx);
    r = Math.min(255, Math.round(r * f));
    g = Math.min(255, Math.round(g * f));
    b = Math.min(255, Math.round(b * f));
  }
  const c1 = r + "," + g + "," + b;
  const c2 = Math.min(255, r + 95) + "," + Math.min(255, g + 95) + "," + Math.min(255, b + 95);
  col1 = c1; col2 = c2;
  applyTheme(c1, c2);
  document.querySelector(".ambient-bg").style.background = ambientBackground(c1, c2);
}

// 从封面 img 提取主色调，返回 "r,g,b" 字符串（无全局副作用，供专辑墙选中发光用）
// 专辑墙选中发光：取正在播放歌曲封面主色（col1）做外发光，淡而柔和；未播放回退默认柔光
function applyCoverGlow(card) {
  const cEl = card.querySelector(".album-cover, .folder-cover");
  if (!cEl) return;
  const col = col1 || "255, 255, 255";
  cEl.style.boxShadow = "0 12px 22px rgba(0,0,0,.18), 0 0 16px 2px rgba(" + col + ", .3)";
}
function resetCoverGlow(card) {
  const cEl = card.querySelector(".album-cover, .folder-cover");
  if (cEl) cEl.style.boxShadow = "";
}

// ===== 封面加载 =====
// 封面统一走本地 /cover 接口（Go 侧 coverHTTPMiddleware 直出图片二进制），
// 不再把整张图 base64 经 JS 桥传进来：WKWebView 上传大体积 base64 并解码
// data-url 很慢，macOS 首开点专辑封面卡顿即源于此。
function coverUrl(track) {
  const q = new URLSearchParams();
  q.set("p", track.path);
  if (track.archive) {
    q.set("a", track.archive);
    q.set("e", track.entry || "");
  }
  return "/cover?" + q.toString();
}
async function loadCover(track) {
  const img = document.getElementById("coverImg");
  if (!track) { coverIsDefault = true; img.src = defaultCover(); return; }
  img.onload = () => {
    if (track === playingTrack) extractColors(img);
  };
  img.onerror = () => {
    coverIsDefault = true;
    img.src = defaultCover();
    extractColors(null);
  };
  coverIsDefault = false;
  img.src = coverUrl(track);
}

// ===== 音波动画（基于真实音频频谱的跳动柱形） =====
const waveCvs = document.getElementById("waveCanvas");
// 未播放占位控制：empty 类让三行占位字符与面板同色（字符保留，布局不变）
const npMetaEl = document.querySelector(".np-meta");
const waveCtx = waveCvs.getContext("2d");
let analyser = null;       // AnalyserNode（响应真实音频）
let audioCtx = null;
const waveBars = 64;

let waveStyle = localStorage.getItem("orin.waveStyle") || "wave"; // wave|peak|line|dots|blocks
const wavePeaks = new Float32Array(waveBars);    // peak 样式：峰值帽当前高度
const wavePeakVel = new Float32Array(waveBars);  // peak 样式：峰值帽下落速度
const waveVals = new Array(waveBars);            // 复用缓冲区：避免每帧 new Array 造成持续 GC
let _blkHue = [];            // blocks 样式：每柱色相查表（waveBars 恒定，预计算一次）
let _blkHueN = -1;           // 上次预计算的柱数，变化时重建
let _ledHue = [], _ledHueMax = -1; // led 样式：每段色相查表（依赖 H→maxSeg，变化时重建）
// 渐变颜色字符串缓存：c1/c2 播放中通常不变，避免每帧为每根柱重复拼接 "rgba(...)"
let _gradInk = { c1: "", c2: "", a95: "", a4: "", c2a9: "", a9: "", a22: "", light: null, pkA95: "", pkA28: "", c1p: "", c2p: "" };

function resizeWave() {
  const w = waveCvs.parentElement.clientWidth;
  waveCvs.width = w * 2; waveCvs.height = 84 * 2;
  waveCvs.style.width = w + "px"; waveCvs.style.height = "84px";
}

// 播放引擎已在 Go 后端，Web Audio 不再接入 <audio>。
// analyser 保持为 null，drawWave 走伪随机跳动分支展示音波。
function initAudioAnalyser() {
  analyser = null;
}

function drawWave(t) {
  const W = waveCvs.width, H = waveCvs.height;
  waveCtx.clearRect(-100, 0, W + 200, H);
  const playing = document.body.classList.contains("playing");

  // 每根柱子的目标高度（0..1），数据来源优先级：Go 真实频谱 > 伪随机（降级） > 待机微动。
  // 复用预分配数组，避免每帧 new Array 触发持续的分配与 GC。
  const vals = waveVals;
  for (let i = 0; i < waveBars; i++) {
    let h;
    if (lastWave && lastWave.length >= waveBars) {
      h = Math.min(1, Math.max(0, Number(lastWave[i]) || 0));
    } else if (playing) {
      const s1 = Math.sin(i * 0.55 + t * 0.012);
      const s2 = Math.sin(i * 1.8 + t * 0.02);
      h = Math.abs(s1) * 0.55 + Math.abs(s2) * 0.45 + 0.15;
    } else {
      h = 0.05 + Math.abs(Math.sin(i * 0.7)) * 0.05;
    }
    vals[i] = Math.max(0.05, h);
  }
  const c1 = col1 || "255,255,255", c2 = col2 || "255,255,255";
  // 完整颜色字符串缓存：仅 c1/c2 变化时重拼（播放中通常不变）
  if (_gradInk.c1 !== c1 || _gradInk.c2 !== c2) {
    _gradInk.c1 = c1; _gradInk.c2 = c2;
    _gradInk.a95 = "rgba(" + c1 + ", .95)";
    _gradInk.a4  = "rgba(" + c2 + ", .4)";
    _gradInk.c2a9 = "rgba(" + c2 + ", .9)";
    _gradInk.a9  = "rgba(" + c1 + ", .9)";
    _gradInk.a22 = "rgba(" + c1 + ", .22)";
    _gradInk.c1p = "rgba(" + c1 + ", ";
    _gradInk.c2p = "rgba(" + c2 + ", ";
  }
  // peak 白色墨迹与 dots 的 rgba 前缀：依赖 light 主题，变化时才重拼
  const light = document.body.classList.contains("light");
  if (_gradInk.light !== light) {
    _gradInk.light = light;
    const ink = light ? "40,40,48" : "255,255,255";
    _gradInk.pkA95 = "rgba(" + ink + ", .95)";
    _gradInk.pkA28 = "rgba(" + ink + ", .28)";
  }
  const gap = 4, bw = (W - gap * (waveBars - 1)) / waveBars;
  if (waveStyle === "led") drawWaveLED(vals, W, H);
  else if (waveStyle === "peak") drawWavePeak(vals, W, H, bw, gap);
  else if (waveStyle === "line") drawWaveLine(vals, W, H, c1, c2);
  else if (waveStyle === "dots") drawWaveDots(vals, W, H, bw, gap, c1, c2);
  else if (waveStyle === "blocks") drawWaveBlocks(vals, W, H, bw, gap);
  else drawWaveBars(vals, W, H, bw, gap, c1, c2);
  requestAnimationFrame(drawWave);
}

// 默认：居中圆角柱（带主题渐变）
function drawWaveBars(vals, W, H, bw, gap, c1, c2) {
  // 渐变颜色字符串已由 drawWave 按 c1/c2 缓存，直接复用避免每柱每帧拼接
  const gA = _gradInk.a95, gB = _gradInk.a4;
  for (let i = 0; i < vals.length; i++) {
    const h = vals[i] * H * 0.85;
    const x = i * (bw + gap);
    const y = (H - h) / 2;
    const grad = waveCtx.createLinearGradient(0, y, 0, y + h);
    grad.addColorStop(0, gA);
    grad.addColorStop(1, gB);
    waveCtx.fillStyle = grad;
    const rad = Math.min(bw / 2, h / 2);
    waveCtx.beginPath();
    waveCtx.roundRect(x, y, bw, h, rad);
    waveCtx.fill();
  }
}

// 细柱 + 峰值点：底部锚定细柱，峰值帽跟随上升、缓慢回落（明显慢于柱体）；纯白色，不随封面主题
function drawWavePeak(vals, W, H, bw, gap) {
  const bw2 = bw * 0.95;
  // 单向发散差异化：基线下移至画布 72%（封面下约 65px），振幅较双向款加倍（0.92H）
  const base = Math.round(H * 0.72);
  for (let i = 0; i < vals.length; i++) {
    const target = vals[i] * H * 0.92;
    if (target >= wavePeaks[i]) { wavePeaks[i] = target; wavePeakVel[i] = 0; }
    else {
      // 峰值帽缓降：极小重力加速 + 低限速，比柱体（瞬时跟随）慢得多
      wavePeakVel[i] = Math.min(0.5, wavePeakVel[i] + 0.08);
      wavePeaks[i] = Math.max(target, wavePeaks[i] - wavePeakVel[i]);
    }
    const x = i * (bw + gap) + (bw - bw2) / 2;
    const y = base - target;
    const grad = waveCtx.createLinearGradient(0, y, 0, base);
    grad.addColorStop(0, _gradInk.pkA95);
    grad.addColorStop(1, _gradInk.pkA28);
    waveCtx.fillStyle = grad;
    waveCtx.fillRect(x, y, bw2, target);
    // 峰值帽（细薄横条）
    const py = Math.max(2, base - wavePeaks[i] - 4);
    waveCtx.fillStyle = _gradInk.pkA95;
    waveCtx.fillRect(x, py, bw2, 2);
  }
}

// 平滑曲线：穿过各柱顶点的二次贝塞尔包络，上下镜像填充
function drawWaveLine(vals, W, H, c1, c2) {
  const n = vals.length, step = W / (n - 1), mid = H / 2;
  const amp = (i) => vals[i] * H * 0.42;
  waveCtx.beginPath();
  waveCtx.moveTo(0, mid - amp(0));
  for (let i = 1; i < n; i++) {
    const xc = (i - 0.5) * step, yc = mid - (amp(i - 1) + amp(i)) / 2;
    waveCtx.quadraticCurveTo((i - 1) * step, mid - amp(i - 1), xc, yc);
  }
  waveCtx.lineTo(W, mid - amp(n - 1));
  for (let i = n - 1; i > 0; i--) {
    const xc = (i - 0.5) * step, yc = mid + (amp(i) + amp(i - 1)) / 2;
    waveCtx.quadraticCurveTo(i * step, mid + amp(i), xc, yc);
  }
  waveCtx.closePath();
  const grad = waveCtx.createLinearGradient(0, 0, 0, H);
  grad.addColorStop(0, _gradInk.a9);
  grad.addColorStop(0.5, _gradInk.a22);
  grad.addColorStop(1, _gradInk.c2a9);
  waveCtx.fillStyle = grad;
  waveCtx.fill();
}

// 圆点阵：LED 风格，底部向上堆叠圆点，越高越亮
function drawWaveDots(vals, W, H, bw, gap, c1, c2) {
  const pitch = 14, r = 4;
  const base = Math.round(H * 0.72); // 单向发散：基线下移，振幅加倍（与流星坠雨一致）
  const maxDots = Math.max(1, Math.floor((H * 0.92) / pitch));
  const p1 = _gradInk.c1p, p2 = _gradInk.c2p; // 已缓存 "rgba(c1/c2, " 前缀
  for (let i = 0; i < vals.length; i++) {
    const lit = Math.round(vals[i] * maxDots);
    const x = i * (bw + gap) + bw / 2;
    for (let d = 0; d < lit; d++) {
      const y = base - 8 - d * pitch;
      waveCtx.beginPath();
      waveCtx.arc(x, y, r, 0, Math.PI * 2);
      waveCtx.fillStyle = (d >= lit - 1 ? p1 : p2) + (0.35 + 0.6 * d / maxDots) + ")";
      waveCtx.fill();
    }
  }
}

// 彩虹方块：方块堆叠柱，色相沿频段从左（紫）到右（橙红）渐变，底部锚定，越高越亮
function drawWaveBlocks(vals, W, H, bw, gap) {
  const size = Math.max(2, bw);
  const pitch = size + 2;
  const base = Math.round(H * 0.72); // 单向发散：基线下移，振幅加倍（与流星坠雨一致）
  const maxBlk = Math.max(1, Math.floor((H * 0.92) / pitch));
  const n = vals.length;
  // 每柱色相查表（依赖 n，恒定）：避免每帧做浮点映射与字符串拼接
  if (_blkHueN !== n) {
    _blkHueN = n; _blkHue = new Array(n);
    for (let i = 0; i < n; i++) _blkHue[i] = 285 - (i / (n - 1)) * 265; // 285(紫) → 20(橙红)
  }
  for (let i = 0; i < n; i++) {
    const lit = Math.round(vals[i] * maxBlk);
    const hue = _blkHue[i];
    const x = i * (bw + gap);
    for (let d = 0; d < lit; d++) {
      const y = base - 4 - (d + 1) * pitch + 2;
      const light = 45 + 20 * (d / maxBlk); // 越高越亮
      waveCtx.fillStyle = "hsl(" + hue + ", 90%, " + light + "%)";
      const rad = Math.min(2, size / 3);
      waveCtx.beginPath();
      waveCtx.roundRect(x, y, size, size, rad);
      waveCtx.fill();
    }
  }
}

// LED 点阵条：经典频谱仪，16 根宽柱，分段横条堆叠，绿→黄→红渐变
function drawWaveLED(vals, W, H) {
  const n = 16;                       // 固定 16 根柱子
  const gap = 2;
  const bw = (W - gap * (n - 1)) / n; // 宽柱
  const segH = Math.max(3, Math.floor(H / 30));
  const segGap = Math.max(1, Math.floor(segH * 0.35));
  const pitch = segH + segGap;
  const base = Math.round(H * 0.72);  // 与其他单向发散样式对齐，避免遮挡下方文字
  const maxSeg = Math.floor((H * 0.68) / pitch);
  const srcN = vals.length;
  // 每段色相查表（依赖 maxSeg→H）：避免每帧对每段做浮点映射
  if (_ledHueMax !== maxSeg) {
    _ledHueMax = maxSeg; _ledHue = new Array(maxSeg);
    for (let d = 0; d < maxSeg; d++) _ledHue[d] = Math.max(0, 120 * (1 - (d / maxSeg) * 1.5));
  }
  waveCtx.save();
  waveCtx.globalAlpha = 0.60;
  for (let i = 0; i < n; i++) {
    // 64→16 降采样：取对应区间平均值
    const start = Math.floor(i * srcN / n);
    const end = Math.floor((i + 1) * srcN / n);
    let sum = 0, cnt = 0;
    for (let j = start; j < end && j < srcN; j++) { sum += vals[j]; cnt++; }
    let v = cnt > 0 ? sum / cnt : vals[Math.min(start, srcN - 1)];
    // 线性映射，floor 避免低音量被 round 进位到 2 段
    let lit;
    if (v < 0.02) {
      lit = 0; // 近似静音：不点亮
    } else {
      lit = Math.max(1, Math.floor(v * maxSeg));
      if (lit > maxSeg) lit = maxSeg;
    }
    const x = i * (bw + gap);
    for (let d = 0; d < lit; d++) {
      const y = base - (d + 1) * pitch;
      // 色相压缩：d/maxSeg*1.5 让红色在 67% 高度即可达（已预计算查表）
      waveCtx.fillStyle = "hsl(" + _ledHue[d] + ", 100%, 50%)";
      waveCtx.fillRect(x, y, bw, segH);
    }
  }
  waveCtx.restore();
}

// ===== 播放控制 =====
function playIndex(i) {
  if (i < 0 || i >= tracks.length) return;
  playListId = activeListId; // 播放队列归属当前列表：之后切到别的列表查看也不会改变队列
  playTrackObject(tracks[i], i);
}

// 播放一首曲目。viewIdx 是它在“当前显示列表”中的下标（不在当前列表时为 -1），
// 只影响高亮/选中，不影响播放队列归属（playListId）。
function playTrackObject(t, viewIdx) {
  if (!t) return;
  stopped = false;        // 开始新播放，清除停止状态
  current = viewIdx;
  playingTrack = t;       // 记录正在播放的曲目，跨列表切换后可切回定位
  selected = viewIdx;
  selTracks.clear();
  if (viewIdx >= 0) selTracks.add(t); // 播放即单选该曲
  renderNowPlaying();
  // 即将加载新曲，先归零进度显示
  document.getElementById("curTime").textContent = "0:00";
  document.getElementById("totTime").textContent = "0:00";
  document.getElementById("seek").value = 0;
  setSeekFill(0, 1);
  // 音频 CD 轨道：经 MCI 光驱硬件播放，与文件播放（libav+oto）分开处理
  if (t.isCD) {
    cdMode = true;
    cdStartPoller();
    updatePlayingMarks();
    return Call.ByID(MID.cdPlay, t.trackNo).then(err => {
      if (err) {
        document.body.classList.remove("playing");
        document.getElementById("npTitle").textContent = "无法播放CD — " + (t.title || "");
        document.getElementById("npFormatInfo").textContent = "";
      }
    });
  }
  // 从 CD 切回文件播放：复位 CD 会话与轮询
  if (cdMode) { cdStopPoller(); cdMode = false; }
  // 交由 Go 后端：libav 解码 + oto 直送声卡。cueOffset/cueEnd 由后端定位与限长。
  // promise 在 resolve 时后端 Load 已完成，供恢复播放等场景 await 后再 seek
  // 压缩包音轨需物化，大整轨可能耗时较长 → 物化期间封面区显示“正在加载…”遮罩
  if (t.archive) showLoading();
  const p = Call.ByID(MID.play, t.path, t.cueOffset || 0, t.cueEnd || 0, t.archive || "", t.entry || "").then(err => {
    hideLoading();
    if (err) {
      document.body.classList.remove("playing");
      document.getElementById("npTitle").textContent = "无法播放 — " + (t.title || t.path);
      document.getElementById("npFormatInfo").textContent = "";
    }
  });
  loadCover(t);
  loadLyricsFor(t);
  updatePlayingMarks(); // 只刷新正在播放/选中标记，不重建列表，避免闪烁
  return p;
}

// 启动时恢复上次播放的曲目与进度（静音加载→定位→恢复音量，避免开机响一声）。
// 与"打开时自动播放"组合：自动播放开启时定位后继续播放，关闭时恢复为暂停态只保留曲目与进度。
// 返回是否成功恢复（失败时调用方可回退到自动播放列表第一首）。
async function restoreLastPlay() {
  if (!rememberPlay || !Call) return false;
  let st = null;
  try { st = await Call.ByID(MID.getLastPlay); } catch (_) {}
  if (!st || !st.path) return false;
  // 跨全部播放列表查找上次播放的曲目；不在当前列表时自动切换过去
  // 跳过“我喜爱的 / 专辑播放”这类聚合虚拟列表（它们只是其它列表曲目的视图）：
  // 否则已收藏的歌曲会先在聚合列表里命中，导致启动时错误地切到“我喜爱的”而非其归属列表
  let list = null, idx = -1;
  for (const p of playlists) {
    if (p.isFav || p.isAlbum || p.isFolder) continue;
    const i = p.tracks.findIndex(t => t.path === st.path && (t.cueOffset || 0) === (st.cueOffset || 0) && (t.archive || "") === (st.archive || "") && (t.entry || "") === (st.entry || ""));
    if (i >= 0) { list = p; idx = i; break; }
  }
  if (!list || idx < 0) return false;
  tracks = list.tracks;
  if (list.id !== activeListId) {
    switchPlaylist(list.id, { silent: true, noCommit: true });
    tracks = list.tracks;
  }
  const savedVol = currentVolume || 0.8;
  lastPlaySave = Date.now(); // 抑制恢复瞬间的节流落盘，避免用 pos=0 覆盖存档
  try {
    await Call.ByID(MID.setVolume, 0);
    await playIndex(idx); // 复用：列表选中/封面/歌词/引擎加载；await 等后端 Load 真正完成
    if (st.pos > 0) await Call.ByID(MID.seek, st.pos); // Load 完成后 seek 才不会被丢弃（冷启动可能超过 300ms）
    if (!autoPlay) await Call.ByID(MID.pause); // 未开自动播放：恢复为暂停态；已开：定位后保持播放
    document.getElementById("curTime").textContent = fmtTime(st.pos);
    await Call.ByID(MID.setVolume, savedVol);
    return true;
  } catch (_) {
    try { Call.ByID(MID.setVolume, savedVol); } catch (_) {}
    return false;
  }
}

function togglePlay() {
  if (current < 0) {
    // 跨列表播放：当前查看的列表里没有正在播放的曲目
    if (playingTrack) {
      if (stopped) { stopped = false; playTrackObject(playingTrack, tracks.indexOf(playingTrack)); }
      else Call.ByID(MID.toggle);
      return;
    }
    if (tracks.length) playIndex(0);
    return;
  }
  if (stopped) {
    stopped = false;
    // 停止后重新加载：优先恢复播放队列里的那首，保持队列归属不变
    if (playingTrack) { playTrackObject(playingTrack, tracks.indexOf(playingTrack)); return; }
    if (current >= 0) playIndex(current);
    return;
  }
  if (cdMode && tracks[current] && tracks[current].isCD) { Call.ByID(MID.cdToggle); return; }
  Call.ByID(MID.toggle);
}
// 播放队列 = 开始播放时所在的列表（playListId）。只是切换查看的列表时队列不变，
// 避免“我喜爱的”与原列表共享同一首歌时，切歌串到正在查看的列表里。
function playbackQueue() {
  const p = playlists.find(x => x.id === playListId);
  return (p && Array.isArray(p.tracks) && p.tracks.length) ? p.tracks : tracks;
}

// 在播放队列里推进到第 n 首：只切换播放、不改变当前查看的列表；
// 若该曲恰好在当前查看的列表里，同时高亮它，否则 current 置 -1。
function playFromQueue(queue, n) {
  const t = queue[n];
  if (!t) return;
  playTrackObject(t, tracks.indexOf(t));
}

function randomIndexIn(len, exclude) {
  if (len <= 1) return 0;
  let r = Math.floor(Math.random() * len);
  while (r === exclude) r = Math.floor(Math.random() * len);
  return r;
}

function next(auto = false) {
  if (playingTrack == null) return;
  const queue = playbackQueue();
  const cur = queue.indexOf(playingTrack);
  if (cur < 0) return; // 正在播放的曲目已不在队列中，无法推进
  let n;
  if (playMode === "shuffle") {
    n = randomIndexIn(queue.length, cur); // 随机下一曲（尽量避开当前曲）
  } else if (playMode === "one" && auto) { n = cur; }
  else if (playMode === "all" && auto && cur === queue.length - 1) { n = 0; }
  else n = cur + 1;
  if (n >= queue.length) {
    if (playMode === "all") n = 0;
    else { if (cdMode) { Call.ByID(MID.cdStop); } else { Call.ByID(MID.stop); } return; }
  }
  playFromQueue(queue, n);
}
function prev() {
  if (playingTrack == null) return;
  const queue = playbackQueue();
  const cur = queue.indexOf(playingTrack);
  if (cur < 0) return;
  if (cur <= 0) {
    if (cdMode && playingTrack.isCD) { Call.ByID(MID.cdSeek, 0); }
    else Call.ByID(MID.seek, 0);
    return;
  }
  playFromQueue(queue, cur - 1);
}

// ===== 音频CD播放（MCI） =====
// cdMode：当前正在播放 CD 轨道；cdTickTimer：CD 状态轮询定时器。
let cdMode = false;
let cdTickTimer = null;

function cdStartPoller() {
  if (cdTickTimer) return;
  cdTickTimer = setInterval(cdTick, 250);
}
function cdStopPoller() {
  if (cdTickTimer) { clearInterval(cdTickTimer); cdTickTimer = null; }
}

// cdTick 周期性读取 CD 状态刷新界面；检测到轨道结束自动进下一首。
function cdTick() {
  if (!cdMode) { cdStopPoller(); return; }
  Call.ByID(MID.cdState).then(st => {
    if (!st || !st.active) { cdStopPoller(); cdMode = false; return; }
    const isPlay = !!st.playing;
    playing = isPlay;
    applyPlayBtn();
    document.body.classList.toggle("playing", isPlay);
    if (coverStyle === "dynamic" || coverStyle === "cassette") { if (isPlay) dynStart(); else dynStop(); }
    setLyricFollow(isPlay);
    document.getElementById("btnStop").classList.remove("active");
    if (current < 0 || !tracks[current] || !tracks[current].isCD) { cdStopPoller(); cdMode = false; return; }
    const t = tracks[current];
    // 光驱当前轨道与列表项不一致 → 已串轨/到达下一首，同步并自动进下首
    if (st.track > 0 && st.track !== t.trackNo) {
      cdAdvanceToTrack(st.track);
      return;
    }
    const cur = st.pos || 0, dur = st.dur || 0;
    document.getElementById("curTime").textContent = fmtTime(cur);
    document.getElementById("totTime").textContent = fmtTime(dur);
    document.getElementById("seek").max = dur || 100;
    document.getElementById("seek").value = Math.min(cur, dur || cur);
    setSeekFill(cur, dur || 1);
    updateLyrics(Math.max(0, cur) * 1000);
    // 轨道播到末尾（MCI 会停在 to 位置）→ 自动进下一首
    if (dur > 0 && cur >= dur - 0.8 && !isPlay) cdAutoNext(false);
  }).catch(() => {});
}

// cdAdvanceToTrack 把播放焦点切到指定轨道号对应的列表项并自动播放。
function cdAdvanceToTrack(trackNo) {
  const idx = tracks.findIndex(x => x.isCD && x.trackNo === trackNo);
  if (idx >= 0 && idx !== current) { playIndex(idx); return; }
  cdTick(); // 位置未变，继续
}

// cdAutoNext 轨道播完自动进下一首（遵循 loop 模式）。
function cdAutoNext(manual) {
  if (playMode === "one") { Call.ByID(MID.cdSeek, 0); return; }
  if (current + 1 < tracks.length && tracks[current + 1] && tracks[current + 1].isCD) {
    playIndex(current + 1);
  } else if (playMode === "all" && tracks.length && tracks[0] && tracks[0].isCD) {
    playIndex(0);
  } else {
    Call.ByID(MID.cdStop);
  }
}

// openCD 检测音频 CD，作为只读播放列表加入并自动播放。
async function openCD() {
  const cdTracks = await Call.ByID(MID.cdOpen).catch(() => null);
  if (!cdTracks || !cdTracks.length) {
    notify(t('cdNotDetected'));
    return;
  }
  // 复用已存在的 CD 只读列表，否则新建一个（排除“我喜爱的”/“专辑播放”虚拟列表）
  let pl = playlists.find(p => p.readonly && !p.isFav && !p.isAlbum);
  if (!pl) { pl = { id: plGenId(), name: "音频CD", readonly: true, tracks: [] }; playlists.push(pl); }
  // 先切到 CD 列表（提交旧列表并停播），再填入新检测到的轨道，避免被旧轨道覆盖
  switchPlaylist(pl.id);
  pl.tracks = cdTracks;
  tracks = cdTracks;
  current = -1;
  selected = -1;
  selTracks.clear();
  collapsedGroups.clear();
  viewTracks = tracks;
  playing = false;
  stopped = false;
  renderPlaylistTabs();
  renderQueue();
  persistTracks(); // CD 轨道不入库（后端跳过 isCD），仅保证列表管理状态一致
  if (tracks.length) playIndex(0);
  notify(t('cdLoaded',{n:cdTracks.length}));
}

function setSeekFill(val, max) {
  const pct = max ? (val / max) * 100 : 0;
  document.getElementById("seek").style.setProperty("--val", pct + "%");
}

document.getElementById("seek").addEventListener("input", function () {
  let target = parseFloat(this.value) || 0;
  // 后端 Position 相对片段起点，进度条值即片段内相对秒，直接传送。
  if (cdMode && tracks[current] && tracks[current].isCD) { Call.ByID(MID.cdSeek, target); return; }
  Call.ByID(MID.seek, target);
});
document.getElementById("vol").addEventListener("input", function () {
  currentVolume = this.value / 100;
  Call.ByID(MID.setVolume, currentVolume);
  this.style.setProperty("--val", this.value + "%");
  saveVolumeDebounced();
});

// 音量按钮：点击弹出/收起音量调节条，点击其它处自动收起
const btnVol = document.getElementById("btnVol");
const volPop = document.getElementById("volPop");
btnVol.addEventListener("click", (e) => {
  e.stopPropagation();
  const open = volPop.classList.toggle("open");
  btnVol.classList.toggle("active", open);
  if (open) closeAllFloaters("volPop");
});
document.addEventListener("click", (e) => {
  if (!volPop.contains(e.target) && e.target !== btnVol) {
    volPop.classList.remove("open");
    btnVol.classList.remove("active");
  }
});
// 音量 - / + 微调
function stepVolume(d) {
  const inp = document.getElementById("vol");
  let v = Math.round(currentVolume * 100) + d;
  v = Math.max(0, Math.min(100, v));
  currentVolume = v / 100;
  Call.ByID(MID.setVolume, currentVolume);
  inp.value = v;
  inp.style.setProperty("--val", v + "%");
  saveVolumeDebounced();
}
document.getElementById("volMinus").addEventListener("click", (e) => { e.stopPropagation(); stepVolume(-5); });
document.getElementById("volPlus").addEventListener("click", (e) => { e.stopPropagation(); stepVolume(5); });

// ===== 封面双击：切换回正在播放的列表并定位到正在播放的歌曲 =====
// 未播放/停止时无效。
function findPlayingList() {
  if (playingTrack == null) return null;
  // 优先按播放队列归属（playListId）找，播放从哪个列表发起就属于哪个列表
  const own = playlists.find(x => x.id === playListId);
  if (own && (own.tracks || []).includes(playingTrack)) return own;
  // 兜底：反向查找正在播放曲目归属的实体列表（跳过“我喜爱的/专辑播放”虚拟列表）
  for (const p of playlists) {
    if (p.isFav || p.isAlbum || p.isFolder) continue; // 跳过虚拟列表
    if ((p.tracks || []).includes(playingTrack)) return p;
  }
  return null;
}
function locatePlayingTrack() {
  if (stopped) return; // 处于停止状态（播放器已释放）时定位无效
  // 当前显示列表里若没有正在播放的歌，先切回它归属的列表
  if (playingTrack != null && (current < 0 || !tracks[current] || tracks[current] !== playingTrack)) {
    const owner = findPlayingList();
    if (owner && owner.id !== activeListId) {
      switchPlaylist(owner.id, { noCommit: true });
    }
    const nc = (owner ? tracks.indexOf(playingTrack) : -1);
    if (nc < 0) { if (owner) { current = nc; } return; }
    current = nc;
  }
  if (current < 0 || !tracks[current]) return;
  const grpKey = (tracks[current].album || "").trim();
  if (grpKey && collapsedGroups.has(grpKey)) { // 所在分组收起时先展开再定位
    collapsedGroups.delete(grpKey);
    renderQueue();
  }
  const idx = current;
  // renderQueue 保存并会在下一帧恢复滚动位置，滚动定位须排在其恢复之后，
  // 否则会被覆盖导致“第一次双击不定位”。用双层 rAF 确保在恢复后滚动。
  requestAnimationFrame(() => {
    requestAnimationFrame(() => {
      const row = queueEl.querySelector('.track[data-idx="' + idx + '"]');
      if (!row) return; // 过滤视图下找不到该行
      row.scrollIntoView({ block: "center", behavior: "smooth" });
      row.classList.add("locate-flash");
      setTimeout(() => row.classList.remove("locate-flash"), 1600);
    });
  });
}
document.getElementById("coverWrap").addEventListener("dblclick", locatePlayingTrack);

// ===== 音效调节（均衡器 + 播放速度）=====
// ===== 音效面板：10 段图形 EQ（推子）+ 高频/中频/低频/速度 旋钮 =====
// EQ 频段（Hz）
const EQ_BANDS = [31, 62, 125, 250, 500, 1000, 2000, 4000, 8000, 16000];

// 图形 EQ 预设：{名称, eq:[10 段 dB], speed:百分比}
// 参考常见播放器（foobar/winamp 等）的经典曲线
const FX_PRESETS = [
  { name: "presetCustom", eq: [0,0,0,0,0,0,0,0,0,0], speed: 100 },
  { name: "presetNormal", eq: [0,0,0,0,0,0,0,0,0,0], speed: 100 },
  { name: "presetPop", eq: [-1,-1,0,1,2,1,1,0,-1,-1], speed: 100 },
  { name: "presetRock", eq: [4,3,1,0,-1,0,1,2,3,4], speed: 100 },
  { name: "presetJazz", eq: [3,2,1,1,0,-1,0,1,2,2], speed: 100 },
  { name: "presetClassical", eq: [4,3,1,-1,-2,-1,1,3,4,4], speed: 100 },
  { name: "presetElectronic", eq: [5,3,2,1,0,0,1,3,4,5], speed: 100 },
  { name: "presetBass", eq: [8,6,4,3,1,0,-1,-2,-2,-3], speed: 100 },
  { name: "presetVocalEnh", eq: [-3,-2,-1,2,4,4,1,1,2,2], speed: 100 },
  { name: "presetTrebleBoost", eq: [-2,-2,-1,0,1,1,2,3,5,7], speed: 100 },
  { name: "presetDance", eq: [6,5,3,1,0,-1,-1,1,3,4], speed: 100 },
];

// 填充预设下拉
const presetSel = document.getElementById("fxPreset");
FX_PRESETS.forEach((p, i) => {
  const opt = document.createElement("option");
  opt.value = i;
  opt.textContent = t(p.name); opt.dataset.i18n = p.name;
  presetSel.appendChild(opt);
});

// ===== 自绘下拉框 =====
// WebView2 原生 select 弹层带白边且无法通过 CSS 修改，故隐藏原生 select（保留作数据桥），
// 用自绘按钮+列表替代；现有代码对 select 的 value 读写与 change 监听完全不受影响。
// 所有自绘下拉框注册表：打开任意一个时自动收起其它（按钮点击 stopPropagation 会拦截
// document 级关闭监听，故必须在 open 时显式互斥）
const cdropAll = [];
function enhanceSelect(sel) {
  if (!sel || sel.dataset.cdrop) return;
  sel.dataset.cdrop = "1";
  sel.classList.add("cdrop-native");

  const wrap = document.createElement("div");
  wrap.className = "cdrop" + (sel.classList.contains("set-select") ? " set-select" : "");
  sel.parentNode.insertBefore(wrap, sel);
  wrap.appendChild(sel);

  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "cdrop-btn";
  const btnText = document.createElement("span");
  btnText.className = "cdrop-text";
  const arrow = document.createElement("span");
  arrow.className = "cdrop-arrow";
  btn.appendChild(btnText);
  btn.appendChild(arrow);
  const list = document.createElement("div");
  list.className = "cdrop-list";
  wrap.appendChild(btn);
  wrap.appendChild(list);

  function rebuild() {
    list.innerHTML = "";
    Array.from(sel.options).forEach((opt) => {
      const item = document.createElement("div");
      item.className = "cdrop-item";
      item.textContent = opt.textContent;
      item.dataset.value = opt.value;
      item.addEventListener("click", (e) => {
        e.stopPropagation();
        sel.value = opt.value;
        sel.dispatchEvent(new Event("change", { bubbles: true }));
        close();
      });
      list.appendChild(item);
    });
  }
  function sync() {
    const opt = sel.options[sel.selectedIndex];
    btnText.textContent = opt ? opt.textContent : "";
    Array.from(list.children).forEach((el) => {
      el.classList.toggle("on", el.dataset.value === sel.value);
    });
  }
  function open() {
    cdropAll.forEach((d) => { if (d.wrap !== wrap) d.close(); }); // 互斥：先收起其它下拉
    rebuild();
    sync();
    // 下方空间不足时向上展开
    const r = wrap.getBoundingClientRect();
    list.classList.toggle("up", r.bottom + 250 > window.innerHeight && r.top > 260);
    wrap.classList.add("open");
  }
  function close() { wrap.classList.remove("open"); }

  cdropAll.push({ wrap, close });
  btn.addEventListener("click", (e) => {
    e.stopPropagation();
    wrap.classList.contains("open") ? close() : open();
  });
  btn.addEventListener("keydown", (e) => { if (e.key === "Escape") close(); });
  document.addEventListener("click", close);

  // 选项动态重建（声卡列表等）后同步
  new MutationObserver(() => { rebuild(); sync(); }).observe(sel, { childList: true });
  // 程序性修改 value / selectedIndex 时同步显示
  const valDesc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value");
  const idxDesc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "selectedIndex");
  Object.defineProperty(sel, "value", {
    configurable: true,
    get() { return valDesc.get.call(this); },
    set(v) { valDesc.set.call(this, v); sync(); },
  });
  Object.defineProperty(sel, "selectedIndex", {
    configurable: true,
    get() { return idxDesc.get.call(this); },
    set(v) { idxDesc.set.call(this, v); sync(); },
  });

  rebuild();
  sync();
}
enhanceSelect(presetSel);
enhanceSelect(document.getElementById("setWaveStyle"));
enhanceSelect(document.getElementById("setAudioDevice"));
enhanceSelect(document.getElementById("setAudioMode"));
enhanceSelect(document.getElementById("setTheme"));
enhanceSelect(document.getElementById("setOutputSampleRate"));
enhanceSelect(document.getElementById("setAudioBufferMs"));
enhanceSelect(document.getElementById("setCueLrcEncoding"));
enhanceSelect(document.getElementById("setCoverStyle"));
enhanceSelect(document.getElementById("setLang"));

// “共享/独占”输出模式仅 Windows WASAPI 有效；macOS / Linux 无此概念，直接隐藏该设置项。
if (!IS_WINDOWS) {
  const modeRow = document.getElementById("setAudioModeRow");
  if (modeRow) modeRow.style.display = "none";
}

// 当前图形 EQ 增益（dB）
let fxEQ = [0,0,0,0,0,0,0,0,0,0];
// 旋钮（tone）状态：低/中/高(dB) + 速度 + 变调(半音)
const TONE = { bass: 0, mid: 0, treble: 0, speed: 1.0, pitch: 0 };

// 启动时从 localStorage 恢复音效设置
try {
  const eq = localStorage.getItem("fx_eq");
  if (eq) { const a = JSON.parse(eq); if (Array.isArray(a) && a.length === 10) fxEQ = a; }
  const tone = localStorage.getItem("fx_tone");
  if (tone) {
    const t = JSON.parse(tone);
    if (t && typeof t === "object") {
      TONE.bass = t.bass ?? 0; TONE.mid = t.mid ?? 0; TONE.treble = t.treble ?? 0;
      TONE.speed = t.speed ?? 1.0; TONE.pitch = t.pitch ?? 0;
    }
  }
} catch (_) {}
// 统一持久化：config.json 优先，localStorage 兜底（Call 未就绪时）
function settingsPayload() {
  return {
    windowSize: window.__winSize || "medium",
    closeToTray: false, // 窗口大小/关闭托盘由 AppService 单独管理，这里只传音效相关
    autoPlay: !!autoPlay,
    waveStyle: waveStyle,
    leftWidth: currentLeftW,
    fxEQ: fxEQ.slice(),
    fxTone: { bass: TONE.bass, mid: TONE.mid, treble: TONE.treble, speed: TONE.speed, pitch: TONE.pitch },
    fxEqMode: eqModeToggle.checked,
    rememberPlay: !!rememberPlay,
    theme: uiTheme,
    coverStyle: coverStyle,
    volume: currentVolume,
    outputSampleRate: outputSampleRate,
    audioBufferMs: audioBufferMs,
    cueLrcEncoding: cueLrcEncoding,
  };
}
function saveAllSettings() {
  const payload = settingsPayload();
  if (Call) {
    Call.ByID(MID.setSettings, payload).catch(() => {});
  }
  // localStorage 兜底 + 方便模块顶层下次读到
  try {
    localStorage.setItem("fx_eq", JSON.stringify(fxEQ));
    localStorage.setItem("fx_tone", JSON.stringify(TONE));
    localStorage.setItem("fx_eqmode", eqModeToggle.checked ? "1" : "0");
    localStorage.setItem("orin.waveStyle", waveStyle);
    localStorage.setItem("orin.autoPlay", autoPlay ? "1" : "0");
    localStorage.setItem("orin.leftW", String(currentLeftW));
    localStorage.setItem("orin.rememberPlay", rememberPlay ? "1" : "0");
    localStorage.setItem("orin.volume", String(currentVolume));
    localStorage.setItem("orin.outputSampleRate", String(outputSampleRate));
    localStorage.setItem("orin.audioBufferMs", String(audioBufferMs));
  } catch (_) {}
}
// 音量变动节流保存：拖动/连点时不频繁写盘，停顿 500ms 后落盘一次
let volSaveTimer = null;
function saveVolumeDebounced() {
  clearTimeout(volSaveTimer);
  volSaveTimer = setTimeout(saveAllSettings, 500);
}
// 音效设置变动的快捷保存
function saveFX() { saveAllSettings(); }

// ---- 渲染 10 段推子 ----
const fxEqEl = document.getElementById("fxEq");
const faderEls = [];
EQ_BANDS.forEach((f, i) => {
  const wrap = document.createElement("div");
  wrap.className = "fx-fader";
  wrap.innerHTML =
    '<div class="fx-fader-track">' +
    '  <div class="fx-fader-fill" data-stop="0"></div>' +
    '  <div class="fx-fader-knob"></div>' +
    '  <input type="range" class="fx-fader-inp" min="-12" max="12" value="' + fxEQ[i] + '" step="1" data-i="' + i + '" />' +
    '</div>' +
    '<div class="fx-fader-freq">' + (f >= 1000 ? (f / 1000) + "k" : f) + '</div>';
  const inp = wrap.querySelector(".fx-fader-inp");
  inp.addEventListener("input", () => onFader(i));
  // 双击置零
  wrap.addEventListener("dblclick", () => {
    if (!wrap.classList.contains("disabled")) {
      faderEls[i].value = 0;
      onFader(i);
    }
  });
  faderEls.push(inp);
  fxEqEl.appendChild(wrap);
  stopFill(i, fxEQ[i]); // 恢复已保存的推子位置
});

// 推子输入：更新 fxEQ 并发送后端
function onFader(i) {
  fxEQ[i] = parseFloat(faderEls[i].value);
  stopFill(i, fxEQ[i]);
  presetSel.value = "0"; // 手动 -> 自定义
  applyEq();
  saveFX();
}

// 更新单个推子的填充条位置（0 为中间），并移动滑块圆点到当前值
// 行程映射到滑轨实际范围（轨道上下各留 12%，即 12%..88% 满行程）
function stopFill(i, v) {
  const track = faderEls[i].closest(".fx-fader-track");
  const fill = track.querySelector(".fx-fader-fill");
  const knob = track.querySelector(".fx-fader-knob");
  const half = Math.abs(v) / 24 * 76; // 0..38（半行程百分比，满程 76%）
  const trackH = track.offsetHeight || 168;
  const knobH = 14; // 推子帽高度
  if (v >= 0) {
    fill.style.top = "auto";
    fill.style.bottom = "50%";
    fill.style.height = half + "%";
    knob.style.top = Math.round((50 - half) / 100 * trackH - knobH / 2) + "px";
  } else {
    fill.style.top = "50%";
    fill.style.bottom = "auto";
    fill.style.height = half + "%";
    knob.style.top = Math.round((50 + half) / 100 * trackH - knobH / 2) + "px";
  }
}

// ---- 旋钮：鼠标直接在旋钮上竖直拖动 ----
const KNOB_RANGE = { bass: [-12, 12], mid: [-12, 12], treble: [-12, 12], speed: [0.5, 2.0], pitch: [-12, 12] };
const KNOB_LABEL = { bass: "fxBassVal", mid: "fxMidVal", treble: "fxTrebleVal", speed: "fxSpeedVal", pitch: "fxPitchVal" };
// 展示用角度映射（-135..+135）
function setKnobAngle(band, v) {
  const r = KNOB_RANGE[band];
  const p = (v - r[0]) / (r[1] - r[0]);
  const el = document.querySelector('.knob[data-band="' + band + '"]');
  if (el) el.style.setProperty("--ang", (-135 + p * 270) + "deg");
}
// 更新旋钮数值显示 + 角度
function refreshKnob(band) {
  const v = TONE[band];
  setKnobAngle(band, v);
  if (band === "speed") {
    document.getElementById(KNOB_LABEL[band]).textContent = v.toFixed(2) + "×";
  } else {
    document.getElementById(KNOB_LABEL[band]).textContent = (v > 0 ? "+" : "") + v;
  }
}

// 把鼠标拖动（竖直/横向均可）映射到数值；滚轮也可微调
document.querySelectorAll(".knob").forEach((knob) => {
  const band = knob.dataset.band;
  const r = KNOB_RANGE[band];
  const pxPerUnit = band === "speed" ? 160 : 24; // 速度 1.0 满程约 160px；EQ 满程 24dB 约 576px
  let dragging = false, startY = 0, startX = 0, startVal = 0;
  const setVal = (v) => {
    if (band === "speed") {
      v = Math.round(v * 20) / 20; // 0.05 步进
      v = Math.max(r[0], Math.min(r[1], v));
      TONE.speed = v;
      applySpeed();
      saveFX();
    } else if (band === "pitch") {
      v = Math.round(v); // 1 半音 = 1 步进
      v = Math.max(r[0], Math.min(r[1], v));
      TONE.pitch = v;
      applyPitch();
      saveFX();
    } else {
      v = Math.round(v);
      v = Math.max(r[0], Math.min(r[1], v));
      TONE[band] = v;
      applyTone();
      saveFX();
    }
    refreshKnob(band);
  };
  knob.addEventListener("pointerdown", (e) => {
    if (knob.closest(".fx-knob")?.classList.contains("disabled")) return; // EQ开时音调钮禁用
    e.preventDefault();
    knob.setPointerCapture(e.pointerId);
    dragging = true;
    startY = e.clientY;
    startX = e.clientX;
    startVal = TONE[band];
  });
  knob.addEventListener("pointermove", (e) => {
    if (!dragging) return;
    // 上拉/右拉增大，下拉/左拉减小（两轴位移叠加，哪个顺手用哪个）
    const delta = ((startY - e.clientY) + (e.clientX - startX)) / pxPerUnit;
    setVal(startVal + delta);
  });
  knob.addEventListener("pointerup", (e) => { dragging = false; });
  knob.addEventListener("pointercancel", (e) => { dragging = false; });
  // 双击置默认
  knob.addEventListener("dblclick", (e) => {
    if (knob.closest(".fx-knob")?.classList.contains("disabled")) return;
    const def = band === "speed" ? 1.0 : 0;
    setVal(def);
  });
  // 滚轮微调：向上滚增大
  knob.addEventListener("wheel", (e) => {
    if (knob.closest(".fx-knob")?.classList.contains("disabled")) return;
    e.preventDefault();
    const step = band === "speed" ? 0.05 : 1;
    setVal(TONE[band] + (e.deltaY < 0 ? step : -step));
  }, { passive: false });
});

// ---- EQ 模式开关：开=图形EQ生效（音调钮置灰禁用）；关=音调钮生效（图形EQ不生效）----
const eqModeToggle = document.getElementById("btnEQMode");
const fxKnobsEl = document.querySelector(".fx-knobs");
// 仅刷新界面（不触后端，供启动时 Call 未就绪前调用）
function applyEQModeUI(on) {
  // 音调钮（低/中/高）：EQ开时置灰禁用；变速/变调不受影响
  document.querySelectorAll(".fx-knob").forEach((k) => {
    const band = k.querySelector(".knob")?.dataset.band;
    if (band === "bass" || band === "mid" || band === "treble") {
      k.classList.toggle("disabled", on);
    }
  });
  // 图形EQ推子：EQ关时置灰禁用
  document.querySelectorAll(".fx-fader").forEach((f) => {
    f.classList.toggle("disabled", !on);
    f.querySelector(".fx-fader-inp").disabled = !on;
  });
  fxEqEl.classList.toggle("fx-eq-off", !on);
  fxKnobsEl.classList.toggle("fx-knobs-off", on);
}
function applyEQMode() {
  const on = eqModeToggle.checked;
  if (Call) Call.ByID(MID.setEQMode, on);
  applyEQModeUI(on);
  saveFX();
}
eqModeToggle.addEventListener("change", applyEQMode);
// 启动时恢复上次状态（默认关）；此时 Call 尚未就绪，仅刷新界面，后端同步在 init 中完成
const _eqModeOn = localStorage.getItem("fx_eqmode") === "1";
eqModeToggle.checked = _eqModeOn;
applyEQModeUI(_eqModeOn);

// ---- 发送到后端 ----
function applyEq() {
  Call.ByID(MID.setEQ,
    fxEQ[0], fxEQ[1], fxEQ[2], fxEQ[3], fxEQ[4],
    fxEQ[5], fxEQ[6], fxEQ[7], fxEQ[8], fxEQ[9]);
}
function applyTone() {
  Call.ByID(MID.setTone, TONE.bass, TONE.mid, TONE.treble);
}
function applySpeed() {
  Call.ByID(MID.setSpeed, TONE.speed);
}
function applyPitch() {
  Call.ByID(MID.setPitch, TONE.pitch);
}

// ---- 预设选择：只影响图形 EQ + 速度，旋钮(tone)独立不变 ----
presetSel.addEventListener("change", () => {
  const p = FX_PRESETS[parseInt(presetSel.value, 10)];
  if (!p) return;
  fxEQ = p.eq.slice();
  faderEls.forEach((inp, i) => {
    inp.value = fxEQ[i];
    stopFill(i, fxEQ[i]);
  });
  if (p.speed !== undefined) {
    TONE.speed = p.speed / 100;
    refreshKnob("speed");
    applySpeed();
  }
  applyEq();
  saveFX();
});

// 按当前 fxEQ 匹配预设并同步下拉框显示（启动恢复时调用，避免值还在却显示"自定义"）
function syncPresetDisplay() {
  let matched = "";
  for (let i = 1; i < FX_PRESETS.length; i++) { // 跳过 0=（自定义）
    const p = FX_PRESETS[i];
    if (p.eq.length === 10 && p.eq.every((v, j) => v === fxEQ[j])) {
      matched = String(i);
      break;
    }
  }
  presetSel.value = matched || (fxEQ.every(v => v === 0) ? "1" : "0"); // 匹配→预设；全零→普通；否则自定义
}

// ---- 重置：全部归零（10段推子 + 低/中/高音旋钮 + 速度 + 变调）----
document.getElementById("btnFxReset").addEventListener("click", (e) => {
  e.stopPropagation();
  presetSel.value = "1"; // 普通
  presetSel.dispatchEvent(new Event("change")); // 归零推子 + 速度
  // 预设不含 tone/变调，这里一并归零并刷新旋钮与后端
  TONE.bass = 0; TONE.mid = 0; TONE.treble = 0; TONE.pitch = 0;
  ["bass", "mid", "treble", "pitch"].forEach(refreshKnob);
  applyTone();
  applyPitch();
  saveFX();
});

// ---- 音效按钮：弹出/收起面板 ----
const btnFx = document.getElementById("btnFx");
const fxPop = document.getElementById("fxPop");
btnFx.addEventListener("click", (e) => {
  e.stopPropagation();
  const open = fxPop.classList.toggle("open");
  btnFx.classList.toggle("active", open);
  if (open) {
    closeAllFloaters("fxPop");
    ["bass", "mid", "treble", "speed", "pitch"].forEach(refreshKnob);
  }
});
document.getElementById("btnFxClose").addEventListener("click", (e) => {
  e.stopPropagation();
  fxPop.classList.remove("open");
  btnFx.classList.remove("active");
});
document.addEventListener("click", (e) => {
  if (!fxPop.contains(e.target) && e.target !== btnFx) {
    fxPop.classList.remove("open");
    btnFx.classList.remove("active");
  }
});
// 初始化推子填充与旋钮角度
faderEls.forEach((inp, i) => stopFill(i, fxEQ[i]));
["bass", "mid", "treble", "speed"].forEach(refreshKnob);
// ===== 后端事件回推 =====
// playback-state：Go 播放引擎每 ~200ms 回推 {playing,pos,dur}（pos/dur 相对片段起点）。
// playback-ended：整曲或 CUE 片段播完，前端据此跳下一首 / 循环。
let lastPlaySave = 0;   // 播放状态落盘节流时间戳
let wasPlaying = false; // 上一帧播放状态（检测暂停瞬间）
let bindBackendEventsDone = false;
function bindBackendEvents() {
  if (bindBackendEventsDone || !Events || !Events.On) return;
  bindBackendEventsDone = true;
  Events.On("playback-state", (ev) => {
    // CD 模式：界面状态由 cdTick 单独刷新，忽略 oto 引擎的空状态，避免互相覆盖
    if (cdMode) return;
    const d = (ev && ev.data) || {};
    const isPlay = !!d.playing;
    playing = isPlay;
    applyPlayBtn();
    document.body.classList.toggle("playing", isPlay);
    // 动态唱片封面：播放时开始旋转，暂停时停在当前角度
    if (coverStyle === "dynamic" || coverStyle === "cassette") { if (isPlay) dynStart(); else dynStop(); }
    setLyricFollow(isPlay); // 播放时跟随歌词，暂停/停止后解除跟随以便自由翻看
    document.getElementById("btnStop").classList.remove("active");
    if (Array.isArray(d.wave) && d.wave.length) lastWave = d.wave;
    const cur = d.pos ? Number(d.pos) : 0;
    const dur = d.dur ? Number(d.dur) : 0;
    document.getElementById("curTime").textContent = fmtTime(cur);
    document.getElementById("totTime").textContent = fmtTime(dur);
    document.getElementById("seek").max = dur || 100;
    document.getElementById("seek").value = Math.min(cur, dur || cur);
    setSeekFill(cur, dur || 1);
    updateLyrics(Math.max(0, cur) * 1000);
    // 记住上次播放状态：播放中每 3s 节流落盘一次，暂停瞬间补存一次
    // 跨列表播放时 current 可能为 -1，用 playingTrack 兜底，避免存档丢失
    const savedTrack = (current >= 0 && tracks[current]) ? tracks[current] : playingTrack;
    if (rememberPlay && savedTrack) {
      const now = Date.now();
      const t = savedTrack;
      const save = () => Call.ByID(MID.setLastPlay, {
        path: t.path, cueOffset: t.cueOffset || 0, cueEnd: t.cueEnd || 0, pos: cur,
        archive: t.archive || "", entry: t.entry || "",
      }).catch(() => {});
      if (isPlay && now - lastPlaySave > 3000) { lastPlaySave = now; save(); }
      else if (!isPlay && wasPlaying) { save(); }
    }
    wasPlaying = isPlay;
    // 播放统计：累计当前曲已听时长，达 70%（且≥30s）记一次完成播放（反复播放每次累计）
    trackStat(isPlay, cur, dur);
  });
  Events.On("playback-ended", () => {
    document.body.classList.remove("playing");
    // 一首播完自动切歌：重置统计，让单曲循环的每一遍都独立累计
    resetTrackStat();
    next(true);
  });

  // 后端在播放/切换时若独占初始化失败，会自动降级回共享并推此事件
  Events.On("audio-mode-degraded", () => {
    notify(t('audioModeDegraded'));
    loadAudioMode();
  });

  // ===== 播放统计模块（近 12 个月）=====
  function statsEmpty() {
    return { bySong: {}, byArtist: {}, byAlbum: {}, monthly: {}, songMeta: {}, lastAt: {} };
  }
  function statsVisible() {
    const p = document.getElementById("panel-stats");
    return p && !p.classList.contains("hidden");
  }
  function saveStats() {
    if (!stats) return;
    const payload = {
      bySong: stats.bySong, byArtist: stats.byArtist, byAlbum: stats.byAlbum,
      monthly: stats.monthly, songMeta: stats.songMeta, lastAt: stats.lastAt,
    };
    try {
      Call.ByID(MID.statsSave, payload).catch(() => {});
      localStorage.setItem("orin.stats", JSON.stringify(payload));
    } catch (_) {
      try { localStorage.setItem("orin.stats", JSON.stringify(payload)); } catch (__) {}
    }
  }
  function resetTrackStat() {
    statTrackKey = null; statListened = 0; statLastPos = 0; statDone = false;
  }
  // 累计当前曲已听时长，达到 70%（且≥30s）记一次“完整播放”（单曲循环每遍独立累计）
  function trackStat(isPlay, cur, dur) {
    if (!stats) return;
    // 跨列表播放时 current 可能为 -1，用 playingTrack 兜底
    const t = (current >= 0 && tracks[current]) ? tracks[current] : playingTrack;
    if (!t) { resetTrackStat(); return; }
    const key = (t.title || t.pathName || t.path) + "\v" + (t.artist || "");
    if (key !== statTrackKey) { statTrackKey = key; statListened = 0; statLastPos = 0; statDone = false; }
    if (!isPlay || dur <= 0) { statLastPos = Math.max(statLastPos, cur); return; }
    // 仅当位置单调前进才累计（拖回/重开造成的回退不虚增已听时长）
    if (cur > statLastPos) statListened += (cur - statLastPos);
    statLastPos = cur;
    if (!statDone && statListened >= Math.max(30, dur * 0.7)) {
      statDone = true;
      recordComplete(t);
    }
  }
  function recordComplete(t) {
    const title = t.title || t.pathName || t.path || "未知";
    const artist = t.artist || "未知艺术家";
    const album = t.album || "未知专辑";
    const key = title + "\v" + artist;
    if (!stats || !stats.bySong) stats = statsEmpty();
    const month = statsMonth(new Date());
    stats.bySong[key] = (stats.bySong[key] || 0) + 1;
    stats.byArtist[artist] = (stats.byArtist[artist] || 0) + 1;
    stats.byAlbum[album] = (stats.byAlbum[album] || 0) + 1;
    stats.monthly[month] = (stats.monthly[month] || 0) + 1;
    stats.songMeta[key] = { title: title, artist: artist, album: album };
    stats.lastAt[key] = Date.now();
    saveStats();
    if (statsVisible()) { renderStatsList(); renderStatsChart(); }
  }
  function renderNeon() {
    document.querySelectorAll("#statsNeon .neon-node").forEach((n) => {
      n.classList.toggle("active", n.dataset.scope === statsScope);
    });
    const glow = document.getElementById("neonGlow");
    const neon = document.getElementById("statsNeon");
    const nodes = neon.querySelector(".neon-nodes");
    if (glow && nodes && neon) {
      const active = neon.querySelector(".neon-node.active");
      if (active) {
        // 光带贴合选中节点：用 offset* 布局坐标（与 top/left 同一坐标系），
        // 避免 getBoundingClientRect 的视口/边框差异导致对不齐。
        glow.style.left = (active.offsetLeft + active.offsetWidth / 2) + "px";
        glow.style.top = (active.offsetTop + active.offsetHeight / 2) + "px";
        glow.style.width = (active.offsetWidth) + "px";
        glow.style.height = "18px"; // 固定高度，中英文行高不同也不影响光带厚度
        // 深浅主题统一：光带取覆盖面色（浅色面板也随封面取色）
        const cs = getComputedStyle(document.body);
        const acc = cs.getPropertyValue("--accent").trim();
        // 未播放/未取封面颜色时 --accent 仍为默认 hex(#ffffff)，此时改用与
        // 累计播放小圆环线一致的默认灰蓝 130,130,160，保证两处色调统一而非刺眼纯白。
        const notPalette = acc.indexOf("#") === 0;
        let r, g, b;
        if (notPalette) {
          r = 130; g = 130; b = 160;
        } else if (acc.startsWith("#") && acc.length >= 7) {
          r = parseInt(acc.slice(1, 3), 16); g = parseInt(acc.slice(3, 5), 16); b = parseInt(acc.slice(5, 7), 16);
        } else if (acc.indexOf(",") >= 0) {
          const p = acc.split(",").map(s => parseInt(s.trim(), 10));
          r = p[0]; g = p[1]; b = p[2];
        }
        if (r !== undefined) {
          glow.style.background = `linear-gradient(90deg, rgba(${r},${g},${b},0), rgba(${r},${g},${b},.5), rgba(${r},${g},${b},0))`;
        }
      }
    }
  }
  function renderStatsList() {
    const box = document.getElementById("statsList");
    if (!box) return;
    // 未播放/未取封面颜色时 --accent 为默认 hex(#ffffff)、--on-accent 近黑，
    // 深色主题下前三名序号白底黑字对比不足。加 .no-palette 让 CSS 用固定可读色；
    // 播放取色后 --accent 变为 r,b,g 数字，移除此类，恢复封面取色效果。
    const cs = getComputedStyle(document.documentElement).getPropertyValue("--accent").trim();
    box.classList.toggle("no-palette", cs.indexOf("#") === 0);
    if (!stats) stats = statsEmpty();
    // 列表与环形占比图共用同一数据源 statsScopeEntries（含一致的二级排序），
    // 确保点击第 i 行与环形第 i 段对应的条目一致。
    const entries = statsScopeEntries();
    const top = entries.slice(0, 10);
    box.innerHTML = "";
    if (!top.length) {
      const empty = document.createElement("div");
      empty.className = "stats-empty";
      empty.textContent = t("statsEmpty");
      box.appendChild(empty);
      return;
    }
    const max = Math.max(1, ...top.map((x) => x.n));
    top.forEach((e, i) => {
      const row = document.createElement("div");
      row.className = "stats-row" + (i < 3 ? " top3" : "");
      // 点击排行行 → 环形占比图中对应扇区弹起高亮
      row.addEventListener("click", (ev) => {
        if (donutSetHover) donutSetHover(i);
      });
      const topRow = document.createElement("div");
      topRow.className = "stats-top";
      const rank = document.createElement("div");
      rank.className = "stats-rank";
      rank.textContent = String(i + 1);
      const main = document.createElement("div");
      main.className = "stats-nowrap";
      const ti = document.createElement("span");
      ti.className = "s-title";
      ti.textContent = e.title;
      main.appendChild(ti);
      if (e.sub) {
        const sep = document.createElement("span");
        sep.className = "s-sep";
        sep.textContent = "·";
        const su = document.createElement("span");
        su.className = "s-meta";
        su.textContent = e.sub;
        main.append(sep, su);
      }
      const cnt = document.createElement("div");
      cnt.className = "stats-count";
      cnt.textContent = e.n;
      topRow.append(rank, main, cnt);
      const bar = document.createElement("div");
      bar.className = "stats-bar";
      const fill = document.createElement("div");
      fill.className = "stats-bar-fill" + (i < 3 ? " top" : "");
      fill.style.width = ((e.n / max) * 100).toFixed(2) + "%";
      bar.appendChild(fill);
      row.append(topRow, bar);
      box.appendChild(row);
    });
  }
  function renderStatsChart() {
    const cv = document.getElementById("statsChart");
    const wrap = document.querySelector(".stats-chart-box");
    if (!cv || !wrap) return;
    const W = wrap.clientWidth, H = wrap.clientHeight;
    if (!W || !H) return;
    const dpr = window.devicePixelRatio || 1;
    cv.width = W * dpr; cv.height = H * dpr;
    cv.style.width = W + "px"; cv.style.height = H + "px";
    const ctx = cv.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, W, H);
    if (!stats) stats = statsEmpty();
    const now = new Date();
    const months = [];
    for (let i = STAT_MONTHS - 1; i >= 0; i--) months.push(statsMonth(new Date(now.getFullYear(), now.getMonth() - i, 1)));
    const vals = months.map((m) => stats.monthly[m] || 0);
    const max = Math.max(1, ...vals);
    const padL = 6, padR = 6, padT = 8, padB = 16;
    const iw = W - padL - padR, ih = H - padT - padB;
    const xs = vals.map((_, i) => padL + (months.length <= 1 ? iw / 2 : (i * iw) / (months.length - 1)));
    const ys = vals.map((v) => padT + ih - (v / max) * ih);
    const c = document.body.classList.contains("light") ? "80,80,90" : (col1 || "120,120,120");
    // 横向网格线
    ctx.strokeStyle = document.body.classList.contains("light") ? "rgba(0,0,0,.07)" : "rgba(255,255,255,.06)";
    ctx.lineWidth = 1;
    for (let g = 0; g <= 4; g++) {
      const gy = padT + (ih * g) / 4;
      ctx.beginPath(); ctx.moveTo(padL, gy); ctx.lineTo(W - padR, gy); ctx.stroke();
    }
    // 平滑曲线路径（三次贝塞尔，让折线变成流畅的曲线而不过冲），面积与描边共用
    const smoothPath = () => {
      const n = xs.length;
      ctx.moveTo(xs[0], ys[0]);
      for (let i = 0; i < n - 1; i++) {
        const x0 = xs[Math.max(0, i - 1)], x1 = xs[i], x2 = xs[i + 1], x3 = xs[Math.min(n - 1, i + 2)];
        const c1x = x1 + (x2 - x0) / 6, c1y = ys[i] + (ys[i + 1] - ys[Math.max(0, i - 1)]) / 6;
        const c2x = x2 - (x3 - x1) / 6, c2y = ys[i + 1] - (ys[Math.min(n - 1, i + 2)] - ys[i]) / 6;
        ctx.bezierCurveTo(c1x, c1y, c2x, c2y, x2, ys[i + 1]);
      }
    };
    // 面积渐变填充：上边缘同用平滑曲线，再向下闭合到画布底部
    const grad = ctx.createLinearGradient(0, padT, 0, padT + ih);
    grad.addColorStop(0, "rgba(" + c + ", .32)");
    grad.addColorStop(1, "rgba(" + c + ", .02)");
    ctx.beginPath();
    smoothPath();
    ctx.lineTo(xs[xs.length - 1], padT + ih);
    ctx.lineTo(xs[0], padT + ih);
    ctx.closePath();
    ctx.fillStyle = grad;
    ctx.fill();
    // 平滑曲线描边
    ctx.beginPath();
    smoothPath();
    ctx.strokeStyle = "rgb(" + c + ")";
    ctx.lineWidth = 1.8;
    ctx.lineJoin = "round";
    ctx.lineCap = "round";
    ctx.stroke();
    // 数据点
    for (let i = 0; i < vals.length; i++) {
      ctx.beginPath(); ctx.arc(xs[i], ys[i], 2.2, 0, Math.PI * 2);
      ctx.fillStyle = "rgb(" + c + ")";
      ctx.fill();
    }
    // 底部月份标签：连续 12 个月全部显示，有数据的月份在对应位置即会呈现
    ctx.font = "9.5px sans-serif";
    ctx.textAlign = "center";
    ctx.fillStyle = document.body.classList.contains("light") ? "rgba(0,0,0,.45)" : "rgba(255,255,255,.45)";
    vals.forEach((_, i) => {
      if (i % 2 !== 0) return; // 隔月显示月份文字，避免拥挤
      ctx.fillText(String(months[i].slice(5)) + translate('statsChartMonth'), xs[i], H - 4);
    });
    statsChartData = { xs: xs, ys: ys, months: months, vals: vals };
  }
  function renderStatsAll() {
    if (!stats) stats = statsEmpty();
    renderNeon();
    renderStatsList();
    renderStatsChart();
    renderDonut();
  }
  // 按当前档位(song/artist/album)收集播放统计条目，供环形占比图与排行列表共用。
  // 排序须与 renderStatsList 完全一致（次数 → 最近播放 → 标题），否则点击列表行
  // 与环形扇区的索引会错位。
  function statsScopeEntries() {
    const out = [];
    const lastAt = stats.lastAt || {};
    if (statsScope === "song" && stats.bySong) {
      for (const k in stats.bySong) {
        const meta = stats.songMeta && stats.songMeta[k];
        out.push({ n: stats.bySong[k], title: meta ? meta.title : (k.split("\v")[0] || ""), sub: (meta && meta.artist) || "", last: lastAt[k] || 0 });
      }
    } else if (statsScope === "artist" && stats.byArtist) {
      const artLast = {};
      for (const mk in stats.songMeta) {
        const a = stats.songMeta[mk].artist || "";
        const ts = lastAt[mk] || 0;
        if (!(a in artLast) || ts > artLast[a]) artLast[a] = ts;
      }
      for (const k in stats.byArtist) out.push({ n: stats.byArtist[k], title: k, sub: "", last: artLast[k] || 0 });
    } else if (statsScope === "album" && stats.byAlbum) {
      const albLast = {};
      const albArt = {};
      for (const mk in stats.songMeta) {
        const m = stats.songMeta[mk];
        const ts = lastAt[mk] || 0;
        if (!(m.album in albLast) || ts > albLast[m.album]) albLast[m.album] = ts;
        if (m.album && !albArt[m.album]) albArt[m.album] = m.artist || "";
      }
      for (const k in stats.byAlbum) out.push({ n: stats.byAlbum[k], title: k, sub: albArt[k] || "", last: albLast[k] || 0 });
    }
    out.sort((a, b) => b.n - a.n || (b.last || 0) - (a.last || 0) || a.title.localeCompare(b.title, "zh"));
    return out;
  }
  // 环形占比图（前10 + 其他）。右栏足够宽才显示，否则整体隐藏。
  let donutLastAnimated = null; // 记录上次已播动画的档位，用于"仅切档位播动画"
  function renderDonut() {
    const side = document.getElementById("statsDonutSide");
    const canvas = document.getElementById("donutChart");
    if (!side || !canvas) return;
    // 仅档位切换（或首次）播放入场动画，普通刷新保持静止
    const animate = statsScope !== donutLastAnimated;
    donutLastAnimated = statsScope;
    // 触发条件：主窗口右栏(right-panel)宽 > 窗口总宽 50%
    const rp = side.closest(".right-panel") || document.querySelector(".right-panel");
    const winW = window.innerWidth || document.documentElement.clientWidth || 1;
    const rpW = rp ? rp.clientWidth : 0;
    const show = winW > 0 && rpW / winW > 0.5;
    side.classList.toggle("hidden", !show);
    if (!show || !stats) return;
    // 顶部两个数字圆：累计播放歌曲数 + 本月播放次数
    const now = new Date();
    const cur = now.getFullYear() + "-" + String(now.getMonth() + 1).padStart(2, "0");
    const totalPlays = stats.bySong ? Object.values(stats.bySong).reduce((a, b) => a + b, 0) : 0;
    const monthPlays = (stats.monthly && stats.monthly[cur]) || 0;
    const elT = document.getElementById("donutTotal");
    const elM = document.getElementById("donutMonth");
    if (elT) elT.textContent = totalPlays;
    if (elM) elM.textContent = monthPlays;
    // 环形数据：前10 + 其他
    const entries = statsScopeEntries();
    const total = entries.reduce((s, e) => s + e.n, 0);
    const top = entries.slice(0, 10);
    const topSum = top.reduce((s, e) => s + e.n, 0);
    const other = Math.max(0, total - topSum);
    const segs = top.map((e) => ({ n: e.n, name: e.title || "" }));
    if (other > 0) segs.push({ n: other, other: true, name: t ? t("donutOther") : "其他" });
    // 两个小圆的内侧取色环线（取封面色，随主题/封面变化）
    const base = col1 || "130,130,160";
    document.documentElement.style.setProperty("--donut-ring", "rgba(" + base + ", .45)");
    if (total <= 0) { drawDonutChart(canvas, [], 0, animate); return; }
    drawDonutChart(canvas, segs, total, animate);
  }
  // 把 "r,g,b" 字符串转 [r,g,b]
  function rgbTriplet(str) {
    const m = /([\d.]+)\s*,\s*([\d.]+)\s*,\s*([\d.]+)/.exec(str || "");
    return m ? [+m[1], +m[2], +m[3]] : [128, 128, 128];
  }
  function rgbToHsl(r, g, b) {
    r /= 255; g /= 255; b /= 255;
    const max = Math.max(r, g, b), min = Math.min(r, g, b);
    let h = 0, s = 0; const l = (max + min) / 2;
    if (max !== min) {
      const d = max - min;
      s = l > 0.5 ? d / (2 - max - min) : d / (max + min);
      if (max === r) h = (g - b) / d + (g < b ? 6 : 0);
      else if (max === g) h = (b - r) / d + 2;
      else h = (r - g) / d + 4;
      h /= 6;
    }
    return [h, s, l];
  }
  function hslToRgb(h, s, l) {
    let r, g, b;
    if (s === 0) { r = g = b = l; }
    else {
      const hue2rgb = (p, q, t) => {
        if (t < 0) t += 1; if (t > 1) t -= 1;
        if (t < 1 / 6) return p + (q - p) * 6 * t;
        if (t < 1 / 2) return q;
        if (t < 2 / 3) return p + (q - p) * (2 / 3 - t) * 6;
        return p;
      };
      const q = l < 0.5 ? l * (1 + s) : l + s - l * s;
      const p = 2 * l - q;
      r = hue2rgb(p, q, h + 1 / 3); g = hue2rgb(p, q, h); b = hue2rgb(p, q, h - 1 / 3);
    }
    return [Math.round(r * 255), Math.round(g * 255), Math.round(b * 255)];
  }
  // 绘制带扫入动画的环形占比图（Canvas 手绘）
  let donutSetHover = null; // 供播放统计列表点击锁定环形扇区
  let donutLockIdx = -1; // 持久化的锁定扇区索引（跨 renderDonut 重绘保留弹起）
  function drawDonutChart(canvas, segs, total, animate) {
    const wrap = canvas.parentElement;
    const tip = document.getElementById("donutTip");
    const cssW = wrap.clientWidth || 160, cssH = wrap.clientHeight || 160;
    const dpr = window.devicePixelRatio || 1;
    canvas.width = Math.max(1, Math.round(cssW * dpr));
    canvas.height = Math.max(1, Math.round(cssH * dpr));
    const ctx = canvas.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const cx = cssW / 2, cy = cssH / 2;
    const R = Math.max(10, Math.min(cssW, cssH) / 2 - 18); // 内缩留足凸起阴影空间
    const inR = R * 0.66;
    const RAISE = 6; // hover 时扇区外凸像素
    const base = col1 || "130,130,160";
    const [br, bg, bb] = rgbTriplet(base);
    const [bh, bs, bl] = rgbToHsl(br, bg, bb);
    const timesTxt = t ? t("donutTimes") : "次";
    // 预计算每段颜色与角度区间
    const per = [];
    let acc = 0;
    segs.forEach((seg, i) => {
      let col;
      if (seg.other) col = { r: 150, g: 150, b: 160, a: 0.55 };
      else {
        const hh = bh + i * 0.09;
        const [rr, gg, bbb] = hslToRgb(((hh % 1) + 1) % 1, Math.min(1, bs + 0.10), Math.min(0.68, Math.max(0.52, bl - 0.06)));
        col = { r: rr, g: gg, b: bbb, a: 1 };
      }
      const sweep = (seg.n / total) * Math.PI * 2; // 无留缝，环完全连续
      per.push({ seg, col, start: acc, sweep });
      acc += sweep;
    });
    function segColor(p, al) {
      return p.a < 1 ? "rgba(" + p.r + "," + p.g + "," + p.b + "," + (p.a * al) + ")" : "rgb(" + p.r + "," + p.g + "," + p.b + ")";
    }
    // 混合到白(f>1 变亮)/黑(f<1 变暗)，用于渐变
    function tintColor(p, f) {
      const mix = (c) => Math.max(0, Math.min(255, f > 1 ? c + (255 - c) * (f - 1) : c * f));
      return "rgb(" + Math.round(mix(p.r)) + "," + Math.round(mix(p.g)) + "," + Math.round(mix(p.b)) + ")";
    }
    let hover = -1; // 当前高亮段索引，-1 无
    let locked = donutLockIdx; // 从模块恢复持久锁定，重绘后仍保持弹起
    function hitTest(mx, my, progAngle) {
      const dx = mx - cx, dy = my - cy;
      const dist = Math.sqrt(dx * dx + dy * dy);
      if (dist < inR - 4 || dist > R + RAISE + 4) return -1;
      let rel = Math.atan2(dy, dx) - (-Math.PI / 2);
      while (rel < 0) rel += Math.PI * 2;
      const cur = progAngle * Math.PI * 2;
      if (cur <= 0) return -1;
      let a = 0;
      for (let i = 0; i < per.length; i++) {
        const e = per[i];
        if (a <= rel && rel < Math.min(a + e.sweep, cur)) return i;
        a += e.sweep;
        if (a >= cur) break;
      }
      return -1;
    }
    function drawFrame(p, hidx) {
      ctx.clearRect(0, 0, cssW, cssH);
      // 环底（浅）
      ctx.beginPath(); ctx.fillStyle = "rgba(127,127,150,.10)";
      ctx.arc(cx, cy, R + (hidx >= 0 ? RAISE : 0), 0, Math.PI * 2);
      ctx.arc(cx, cy, inR, 0, Math.PI * 2, true); ctx.fill();
      const endAng = -Math.PI / 2 + p * Math.PI * 2;
      let a = -Math.PI / 2;
      per.forEach((e, i) => {
        const sweep = e.sweep;
        const s = Math.max(0, Math.min(sweep, endAng - a));
        const raised = (i === hidx) && (p >= 1);
        const rR = R + (raised ? RAISE : 0);
        if (s > 0.0005) {
          ctx.save();
          if (raised) { ctx.shadowColor = "rgba(0,0,0,.4)"; ctx.shadowBlur = 14; }
          // 扇形 + 径向渐变（内亮外暗，立体感）
          ctx.beginPath();
          ctx.arc(cx, cy, rR, a, a + s);
          ctx.arc(cx, cy, inR, a + s, a, true);
          ctx.closePath();
          const g = ctx.createRadialGradient(cx, cy, inR * 0.85, cx, cy, rR);
          g.addColorStop(0, tintColor(e.col, raised ? 1.28 : 1.12));
          g.addColorStop(1, tintColor(e.col, raised ? 0.82 : 0.9));
          ctx.fillStyle = g;
          ctx.fill();
          // 顶部高光细条（受光面）
          ctx.beginPath();
          ctx.arc(cx, cy, rR, a, a + s);
          ctx.arc(cx, cy, rR - Math.max(2, rR * 0.1), a + s, a, true);
          ctx.closePath();
          ctx.fillStyle = "rgba(255,255,255,.16)";
          ctx.fill();
          // 边框
          ctx.lineWidth = raised ? 2 : 1;
          ctx.strokeStyle = raised ? "rgba(255,255,255,.5)" : "rgba(0,0,0,.18)";
          ctx.beginPath();
          ctx.arc(cx, cy, rR, a, a + s);
          ctx.arc(cx, cy, inR, a + s, a, true);
          ctx.closePath();
          ctx.stroke();
          ctx.restore();
        }
        a += sweep;
        if (a >= endAng) return;
      });
      // 中心光晕装饰（取封面色）
      const cg = ctx.createRadialGradient(cx, cy, 2, cx, cy, inR * 1.15);
      cg.addColorStop(0, "rgba(" + base + ", .3)");
      cg.addColorStop(1, "rgba(" + base + ", 0)");
      ctx.beginPath(); ctx.arc(cx, cy, inR * 1.15, 0, Math.PI * 2); ctx.fillStyle = cg; ctx.fill();
      ctx.beginPath(); ctx.arc(cx, cy, inR * 0.7, 0, Math.PI * 2); ctx.fillStyle = "rgba(" + base + ", .12)"; ctx.fill();
    }
    let prog = 0, animDone = false;
    const start = performance.now();
    const dur = 900;
    function frame(now) {
      const p = Math.min(1, (now - start) / dur);
      // easeOutBack：带轻微回弹，动画更灵动
      const c1 = 1.70158, c3 = c1 + 1;
      const ease = Math.max(0, 1 + c3 * Math.pow(p - 1, 3) + c1 * Math.pow(p - 1, 2));
      prog = ease;
      drawFrame(ease, hover);
      if (p < 1) requestAnimationFrame(frame); else animDone = true;
    }
    canvas.onmousemove = (ev) => {
      if (!canvas) return;
      const rect = canvas.getBoundingClientRect();
      // 把显示坐标按比例换算回绘制坐标系（canvas 可能被 CSS 缩放拉伸）
      const mx = (ev.clientX - rect.left) * (cssW / (rect.width || 1));
      const my = (ev.clientY - rect.top) * (cssH / (rect.height || 1));
      const idx = hitTest(mx, my, prog);
      if (idx !== hover) { hover = idx; drawFrame(animDone ? 1 : prog, hover); }
      if (idx >= 0) {
        const e = per[idx];
        const pct = (e.sweep / (Math.PI * 2)) * 100;
        tip.innerHTML = "";
        const n1 = document.createElement("div"); n1.className = "dt-name"; n1.textContent = e.seg.name || "";
        const v1 = document.createElement("div"); v1.className = "dt-val"; v1.textContent = e.seg.n + " " + timesTxt + " · " + pct.toFixed(1) + "%";
        tip.appendChild(n1); tip.appendChild(v1);
        tip.classList.remove("hidden");
        const tw = tip.offsetWidth, th = tip.offsetHeight;
        let tx = ev.clientX - rect.left + 14, ty = ev.clientY - rect.top - th - 10;
        if (ty < 4) ty = ev.clientY - rect.top + 18;
        if (tx + tw > cssW) tx = ev.clientX - rect.left - tw - 12;
        tip.style.left = tx + "px"; tip.style.top = ty + "px";
      } else {
        tip.classList.add("hidden");
      }
    };
    // 供 top10 列表点击锁定/弹起对应扇区（持久，跨重绘保留）
    donutSetHover = (i) => {
      donutLockIdx = i >= 0 ? i : -1;
      locked = donutLockIdx; hover = donutLockIdx;
      if (i >= 0 && per[i]) {
        const e = per[i];
        const pct = (e.sweep / (Math.PI * 2)) * 100;
        tip.innerHTML = "";
        const n1 = document.createElement("div"); n1.className = "dt-name"; n1.textContent = e.seg.name || "";
        const v1 = document.createElement("div"); v1.className = "dt-val"; v1.textContent = e.seg.n + " " + timesTxt + " · " + pct.toFixed(1) + "%";
        tip.appendChild(n1); tip.appendChild(v1);
        tip.classList.remove("hidden");
        const tw = tip.offsetWidth, th = tip.offsetHeight;
        let tx = cx - tw / 2, ty = cy - R - th - 8;
        if (ty < 4) ty = 4; // 始终在环上方显示，不掉到环下
        tip.style.left = tx + "px"; tip.style.top = ty + "px";
      } else {
        tip.classList.add("hidden");
      }
      if (animDone) drawFrame(1, hover); else drawFrame(prog, hover);
    };
    canvas.onmouseleave = () => {
      hover = locked >= 0 ? locked : -1;
      tip.classList.add("hidden");
      if (animDone) drawFrame(1, hover);
    };
    // 仅首次/切档位播放入场动画，其余静态重绘
    if (animate) { requestAnimationFrame(frame); }
    else { animDone = true; prog = 1; drawFrame(1, locked >= 0 ? locked : -1); }
  }
  // 霓虹光谱拨杆切换
  const neonEl = document.getElementById("statsNeon");
  if (neonEl) {
    neonEl.addEventListener("click", (e) => {
      const node = e.target.closest(".neon-node");
      if (!node) return;
      if (statsScope === node.dataset.scope) return;
      statsScope = node.dataset.scope;
      renderNeon();
      renderStatsList();
      renderDonut();
    });
  }
  // 窗口尺寸变化时若正在统计页，重绘曲线
  window.addEventListener("resize", () => { if (statsVisible()) { renderStatsChart(); renderDonut(); } });
  // 曲线悬停：显示对应月份的播放数量
  const chartBoxEl = document.querySelector(".stats-chart-box");
  const chartTipEl = document.getElementById("chartTip");
  const chartVlineEl = document.getElementById("chartVline");
  if (chartBoxEl && chartTipEl) {
    chartBoxEl.addEventListener("mousemove", (e) => {
      const d = statsChartData;
      if (!d || !d.months || !d.months.length) return;
      // 页面根节点用了 CSS zoom，e.clientX 是缩放后的视觉像素；必须换算回 CSS 像素，
      // 否则 left 会被 zoom 放大，气泡越移越偏离鼠标。
      const rect = chartBoxEl.getBoundingClientRect();
      const cssW = chartBoxEl.clientWidth || chartBoxEl.offsetWidth || rect.width;
      const zoom = cssW > 0 ? rect.width / cssW : 1;
      const cx = (e.clientX - rect.left) / (zoom || 1);
      const cy = (e.clientY - rect.top) / (zoom || 1);
      const padL = 6, padR = 6;
      const iw = cssW - padL - padR;
      if (iw <= 0 || cx < padL - 18 || cx > cssW - padR + 18) {
        chartTipEl.classList.add("hidden");
        if (chartVlineEl) chartVlineEl.classList.add("hidden");
        return;
      }
      const xAt = (i) => (d.months.length <= 1 ? iw / 2 : padL + (i * iw) / (d.months.length - 1));
      let bi = 0, bd = Infinity;
      for (let i = 0; i < d.months.length; i++) {
        const dist = Math.abs(xAt(i) - cx);
        if (dist < bd) { bd = dist; bi = i; }
      }
      // 竖线吸附到最近月份横轴位置（与绘制坐标系一致：padL + i*iw/(n-1)）
      if (chartVlineEl) {
        chartVlineEl.style.left = xAt(bi) + "px";
        chartVlineEl.classList.remove("hidden");
      }
      chartTipEl.textContent = d.months[bi] + translate('statsChartMonth') + " · " + d.vals[bi] + " " + translate('donutTimes');
      chartTipEl.classList.remove("hidden");
      // 以光标为中心、浮在上方；借用面板左右内边距，边缘几乎不偏移也不会被裁剪
      const half = (chartTipEl.offsetWidth || 0) / 2;
      const px = Math.max(-14 + half + 2, Math.min(cssW + 14 - half - 2, cx));
      chartTipEl.style.transform = "translate(-50%, -130%)";
      chartTipEl.style.left = px + "px";
      chartTipEl.style.top = cy + "px";
    });
    chartBoxEl.addEventListener("mouseleave", () => {
      chartTipEl.classList.add("hidden");
      if (chartVlineEl) chartVlineEl.classList.add("hidden");
    });
  }
  // 从后端拉取最新统计并渲染。必须在 Call 就绪后调用（init 中）以及每次进入“播放统计”面板时调用，
  // 保证权威数据（stats.json）能正确显示，而不依赖初始化时的加载时机。
  function refreshStats() {
    const fallback = () => {
      try { const s = localStorage.getItem("orin.stats"); stats = s ? JSON.parse(s) : statsEmpty(); }
      catch (_) { stats = statsEmpty(); }
      if (!stats || stats.bySong === undefined) stats = statsEmpty();
      renderStatsAll();
    };
    try {
      Call.ByID(MID.statsLoad).then((data) => {
        stats = (data && data.bySong) ? data : statsEmpty();
        renderStatsAll();
        // 启动/切换时布局可能尚未完成，canvas 尺寸为 0 会跳过绘制；延时后再补一次
        setTimeout(() => { if (statsVisible()) renderStatsChart(); }, 80);
      }).catch(fallback);
    } catch (_) { fallback(); }
  }

  // 启动预载由 init() 在 Call 就绪后调用；这里把函数挂到全局，供 init() 跨作用域安全访问
  window.statsRefresh = refreshStats;

  // 任务栏缩略图工具栏按钮（上一首 / 播放暂停 / 下一首）
  Events.On("thumbbar", (ev) => {
    const a = (ev && ev.data && ev.data.action) || "";
    if (a === "prev") prev();
    else if (a === "toggle") togglePlay();
    else if (a === "next") next();
  });
  // 批量导出 MP3 进度：{index,total,file,pct[,done][,cancelled]}，驱动气泡进度条
  Events.On("mp3-export-progress", (ev) => {
    const _d = (ev && ev.data) || {};
    try { jsLog("export-progress active=" + exportProgActive + " pct=" + (typeof _d.pct === "number" ? _d.pct : "?")); } catch (_e) {}
    if (!exportProgActive) return;
    const d = _d;
    const total = d.total || 1;
    const idx = d.done ? total : Math.min(Number(d.index) + 1, total);
    const pct = typeof d.pct === "number" ? d.pct : 0;
    const file = (d.file && d.file !== "") ? "：" + d.file : "";
    showExportProgress(t('exporting') + " " + idx + "/" + total + (file), pct);
  });
  // 托盘右键菜单“设置”入口：唤起前端打开设置面板
  Events.On("open-settings", () => openSettings());
}

// ===== 渲染列表 =====
// 构建黑胶上方的格式信息串：格式|位深|比特率|采样率|声道；位深为 0 时自动省略
function fmtTrackInfo(t) {
  if (!t) return "";
  const parts = [];
  if (t.format) parts.push(t.format.toUpperCase());
  if (t.bitsPerSample) parts.push(t.bitsPerSample + "bit");
  if (t.bitrate) parts.push(t.bitrate + "kbps");
  if (t.sampleRate) parts.push(fmtSampleRate(t.sampleRate));
  if (t.channels) {
    const ch = t.channels === 2 ? "立体声" : (t.channels === 1 ? "单声道" : t.channels + "声道");
    parts.push(ch);
  }
  return parts.join(" | ");
}
function renderNowPlaying() {
  // 跨列表播放时当前查看列表里可能没有正在播放的曲目（current=-1），
  // 此时用 playingTrack 兜底，保证播放器信息栏始终显示真正在播的歌
  const t = (current >= 0 && tracks[current]) ? tracks[current] : playingTrack;
  if (!t) return;
  npMetaEl.classList.remove("np-empty");
  document.getElementById("npTitle").textContent = t.title || t.pathName || t.path;
  document.getElementById("npArtist").textContent = t.artist || translate("unknownArtist");
  // 无专辑信息时用不换行空格占位，保留该行的行高，避免下方进度条等元素上移造成布局跳动
  document.getElementById("npAlbum").textContent = t.album ? (t.album + (t.year ? " · " + t.year : "")) : "\u00A0";
  document.getElementById("npFormatInfo").textContent = fmtTrackInfo(t);
  document.getElementById("tbTitle").textContent = t.title || translate("tbTitle");
  document.getElementById("tbArtist").textContent = t.artist ? " — " + t.artist : "";
}

// 单击仅改变列表高亮（不自动播放，也不改“正在播放”的显示），双击才播放
// Ctrl+单击：切换该曲选中状态（多选）；Shift+单击：选中锚点到该曲的连续区间
function selectTrack(i, e) {
  if (i < 0 || i >= tracks.length) return;
  const t = tracks[i];
  if (e && (e.ctrlKey || e.metaKey)) {
    if (selTracks.has(t)) selTracks.delete(t); else selTracks.add(t);
    selected = i; // 作为下次 Shift 连选的锚点
  } else if (e && e.shiftKey && selected >= 0 && tracks[selected]) {
    const a = Math.min(selected, i), b = Math.max(selected, i);
    selTracks.clear();
    for (let k = a; k <= b; k++) selTracks.add(tracks[k]);
    // 锚点保持不变
  } else {
    selTracks.clear(); selTracks.add(t);
    selected = i;
  }
  updatePlayingMarks(); // 仅移动高亮，不重建列表，避免闪烁
}

// 轻量更新“正在播放/选中”标记：只改现有行的高亮与分组 g-playing，
// 不重建整个列表 DOM（结构未变时可避免双击/单击播放时的闪烁）。
function updatePlayingMarks() {
  const playingAlbum = (current >= 0 && tracks[current] && (tracks[current].album || "").trim()) || "";
  queueEl.querySelectorAll(".track").forEach((row) => {
    const idx = row.dataset.idx !== undefined ? Number(row.dataset.idx) : -1;
    row.classList.toggle("playing", idx >= 0 && idx < tracks.length && selTracks.has(tracks[idx]));
    row.classList.toggle("now", idx === current);
    const thumb = row.querySelector(".track-thumb");
    if (thumb) thumb.classList.toggle("now", idx === current);
  });
  queueEl.querySelectorAll(".track-group").forEach((g) => {
    const key = (g.dataset.album || "").trim();
    g.classList.toggle("g-playing", key === playingAlbum);
  });
}

const queueEl = document.getElementById("queue");
let dragIndex = -1;

// 插入位置指示线
let dragLineEl = null;
function ensureDragLine() {
  if (!dragLineEl || !dragLineEl.isConnected) {
    dragLineEl = document.createElement("div");
    dragLineEl.className = "drag-line";
    dragLineEl.id = "dragline";
    queueEl.appendChild(dragLineEl);
  }
}
function showDragLine(topPx) {
  ensureDragLine();
  dragLineEl.style.top = topPx + "px";
  dragLineEl.style.display = "block";
}
function hideDragLine() {
  if (dragLineEl) dragLineEl.style.display = "none";
}

// 依据鼠标纵坐标计算插入位置（返回在 tracks 数组中的索引）
function computeInsertIdx(clientY, forViewIdx) {
  const rows = Array.from(queueEl.querySelectorAll(".track"));
  if (!rows.length) return 0;
  for (const row of rows) {
    const r = row.getBoundingClientRect();
    if (clientY < r.top + r.height / 2) {
      return parseInt(row.dataset.idx, 10);
    }
  }
  // 低于所有行 → 追加到末尾
  if (forViewIdx) return viewTracks.length; // 视图末尾
  return tracks.length;
}
// 定位指示线到某个 tracks 索引处（顶部）
function positionLineForIdx(idx) {
  // 分组头与曲目行都参与定位：这样插入线可以出现在分组头上方（两组之间）
  const els = Array.from(queueEl.querySelectorAll(".track-group, .track"));
  for (const el of els) {
    const n = parseInt(el.dataset.idx !== undefined ? el.dataset.idx : el.dataset.start, 10);
    if (n >= idx) {
      // 同专辑内拖动：单曲落到本组第一位时，线画在组名下方（第一首行上方），
      // 而非分组头上方。跨专辑移动、整组拖动、目标组已折叠时保持画在分组头上方。
      if (n === idx && el.classList.contains("track-group") && dragIndex >= 0
          && !el.classList.contains("collapsed")
          && tracks[dragIndex] && tracks[idx]
          && (tracks[dragIndex].album || "") === (tracks[idx].album || "")) {
        continue; // 跳过分组头，落到下一元素（本组第一首行）
      }
      showDragLine(el.offsetTop);
      return;
    }
  }
  // 没有更靠后的元素 → 画在列表内容末尾
  const last = els[els.length - 1];
  showDragLine(last ? last.offsetTop + last.offsetHeight : 0);
}

// 外部文件（Wails 原生拦截）在列表上悬浮时，记录/显示插入位置
// 说明：HTML5 dragover 会在 webview 中触发（只是 files 为空），借它拿到坐标
queueEl.addEventListener("dragover", (e) => {
  if (dragGroup) { handleGroupDragOver(e); return; }
  if (dragIndex >= 0) { // 内部单曲重排：容器空白区也允许放置（追加到末尾）
    e.preventDefault(); e.dataTransfer.dropEffect = "move";
    positionLineForIdx(computeInsertIdx(e.clientY));
    return;
  }
  e.preventDefault();
  e.dataTransfer.dropEffect = "copy";
  const insert = computeInsertIdx(e.clientY);
  pendingInsertIdx = insert;
  positionLineForIdx(insert);
});
queueEl.addEventListener("dragleave", (e) => {
  if (dragIndex >= 0 || dragGroup) return;
  if (!e.relatedTarget || !queueEl.contains(e.relatedTarget)) hideDragLine();
});
queueEl.addEventListener("drop", (e) => {
  if (dragGroup) { handleGroupDrop(e); return; }
  if (dragIndex >= 0) { // 内部单曲落在容器空白区
    e.preventDefault();
    queueEl.querySelectorAll(".track").forEach(r => r.classList.remove("drag-over", "dragging"));
    hideDragLine();
    reorder(dragIndex, computeInsertIdx(e.clientY));
  }
  // 外部文件拖入由 Wails files-dropped 处理，此处不拦截
});

function filteredTracks() {
  const q = document.getElementById("searchBox").value.trim().toLowerCase();
  if (!q) return tracks.map((t, i) => ({ t, i }));
  return tracks.map((t, i) => ({ t, i })).filter(x =>
    (x.t.title || "").toLowerCase().includes(q) ||
    (x.t.artist || "").toLowerCase().includes(q) ||
    (x.t.album || "").toLowerCase().includes(q));
}

function renderQueue(opts) {
  opts = opts || {};
  const preserveScroll = opts.preserveScroll !== false; // 切换列表时置 false：不回补旧列表滚动位置
  const st = preserveScroll ? queueEl.scrollTop : 0; // 仅保留滚动位置时才记住（默认行为）
  viewTracks = filteredTracks();
  queueEl.innerHTML = "";
  document.getElementById("listInfo").textContent = viewTracks.length + " " + t('listInfoUnit');
  if (viewTracks.length === 0) {
    queueEl.innerHTML = '<div class="empty">' + t('emptyHint1') + '<br>' + t('emptyHint2') + '<br><br><strong>' + t('emptyHint3') + '</strong></div>';
    return;
  }
  // 按专辑自动分组（相邻且专辑相同的轨道归为一组；无专辑归入独立组）
  let lastAlbum = null;
  let lastArtist = null;
  let groupCoverEl = null;
  let grpCountEl = null;   // 当前组数量显示元素
  let grpCount = 0;        // 当前组曲目计数
  // 当前正在播放的曲目所属专辑（停止/未播放时为 ""）
  const playingAlbum = (current >= 0 && tracks[current] && (tracks[current].album || "").trim()) || "";
  for (let k = 0; k < viewTracks.length; k++) {
    const { t, i } = viewTracks[k];
    const grpKey = (t.album || "").trim();
    const grpCollapsed = collapsedGroups.has(grpKey);
    if (grpKey !== lastAlbum) {
      // 结束上一组：写入数量
      if (grpCountEl) grpCountEl.textContent = grpCount + " " + translate("grpCountUnit");
      // 新专辑组，插入分组头
      lastAlbum = grpKey;
      lastArtist = (t.albumArtist || t.artist || "").trim();
      grpCount = 0;
      groupCoverEl = document.createElement("div");
      groupCoverEl.className = "track-group" + (grpCollapsed ? " collapsed" : "") + (grpKey === playingAlbum && !grpCollapsed ? " g-playing" : "");
      groupCoverEl.dataset.album = grpKey;
      groupCoverEl.dataset.start = i;
      groupCoverEl.draggable = true;
      groupCoverEl.innerHTML =
        '<div class="g-thumb"></div>' +
        '<div class="g-meta">' +
        '<span class="g-title">' + escapeHtml(t.album || translate("unknownAlbum")) + '</span>' +
        '<span class="g-sub">' + escapeHtml(lastArtist || (t.artist || "") || translate("unknownArtist")) + '</span>' +
        '</div>' +
        '<span class="g-count"></span>';
      grpCountEl = groupCoverEl.querySelector(".g-count");
      // 异步加载该组首曲封面（内嵌或同目录 cover.jpg 均可）
      (function (coverEl, tPath, tArch, tEntry) {
        if (!coverEl) return;
        const img = document.createElement("img");
        img.onload = () => { img.style.display = "block"; };
        img.onerror = () => { img.remove(); };
        img.src = coverUrl({ path: tPath, archive: tArch, entry: tEntry });
        coverEl.appendChild(img);
      })(groupCoverEl.querySelector(".g-thumb"), t.path, t.archive || "", t.entry || "");
      // 双击分组头：仅收纳/展开本组（记住并恢复滚动位置，避免回到顶部）
      (function (key) {
        groupCoverEl.addEventListener("dblclick", () => {
          const st = queueEl.scrollTop;
          if (collapsedGroups.has(key)) collapsedGroups.delete(key);
          else collapsedGroups.add(key);
          renderQueue();
          requestAnimationFrame(() => { queueEl.scrollTop = st; });
        });
      })(grpKey);
      // 整组操作：拖拽排序 / 右键整组移除
      (function (el, start) {
        el.addEventListener("dragstart", (e) => {
          if (viewTracks.length !== tracks.length) { e.preventDefault(); return; }
          const g = groupStartEnd(start);
          dragGroup = { a: g.a, b: g.b };
          el.classList.add("dragging");
          e.dataTransfer.effectAllowed = "move";
          try { e.dataTransfer.setData("text/plain", ""); } catch (_) {}
        });
        el.addEventListener("dragover", (e) => {
          if (dragHasFiles(e)) return; // 外部文件：放行，不参与内部排序逻辑
          if (dragGroup) { handleGroupDragOver(e); return; }
          if (dragIndex >= 0) { // 单曲拖过分组头：同样显示插入线
            e.preventDefault(); e.dataTransfer.dropEffect = "move";
            positionLineForIdx(computeInsertIdx(e.clientY));
          }
        });
        el.addEventListener("dragleave", (e) => { if (!e.relatedTarget) hideDragLine(); el.classList.remove("drag-over"); });
        el.addEventListener("drop", (e) => {
          if (dragHasFiles(e)) return; // 外部文件拖入：不拦截，冒泡到根节点由 Wails files-dropped 处理
          if (dragGroup) { e.stopPropagation(); handleGroupDrop(e); return; }
          if (dragIndex >= 0) { // 单曲落在分组头上
            e.stopPropagation(); // 仅内部拖动阻断冒泡，防止容器 drop 重复 reorder
            e.preventDefault();
            queueEl.querySelectorAll(".track").forEach(r => r.classList.remove("drag-over", "dragging"));
            hideDragLine();
            reorder(dragIndex, computeInsertIdx(e.clientY));
          }
        });
        el.addEventListener("dragend", () => { el.classList.remove("dragging"); hideDragLine(); dragGroup = null; });
        el.addEventListener("contextmenu", (e) => { e.preventDefault(); e.stopPropagation(); grpTarget = start; openGrpMenu(e); });
      })(groupCoverEl, i);
      queueEl.appendChild(groupCoverEl);
    }
    grpCount++;
    // 折叠的分组跳过渲染（仅计数）
    if (grpCollapsed) continue;
    const row = document.createElement("div");
    row.className = "track" + (selTracks.has(t) ? " playing" : "") + (i === current ? " now" : "");
    row.draggable = true;
    row.dataset.idx = i;
    row.innerHTML =
      '<span class="track-num">' + (t.trackNo ? String(t.trackNo).padStart(2, "0") : "··") + '</span>' +
      '<div class="track-thumb' + (i === current ? " now" : "") + '"></div>' +
      '<div class="track-info">' +
        '<div class="track-title">' + escapeHtml(t.title || t.path) + '</div>' +
        '<div class="track-artist">' + escapeHtml(t.artist || translate("unknownArtist")) + (t.album ? " — " + escapeHtml(t.album) : "") + '</div>' +
      '</div>' +
      '<span class="track-fav' + (isFavorite(t) ? " on" : "") + '" title="' + translate("trackFav") + '">' +
        '<svg viewBox="0 0 24 24"><path d="M12 21.35l-1.45-1.32C5.4 15.36 2 12.28 2 8.5 2 5.42 4.42 3 7.5 3c1.74 0 3.41.81 4.5 2.09C13.09 3.81 14.76 3 16.5 3 19.58 3 22 5.42 22 8.5c0 3.78-3.4 6.86-8.55 11.54L12 21.35z"/></svg>' +
      '</span>' +
      '<div class="track-stars" title="' + translate("trackRating") + '">' + [1, 2, 3, 4, 5].map((n) => { const on = (t.rating | 0) >= n; return '<span class="star' + (on ? " on" : "") + '" data-n="' + n + '"><svg viewBox="0 0 24 24"><path d="M12 2.4l2.86 6.36 6.86.6-5.19 4.55 1.55 6.72L12 17.2l-6.08 3.63 1.55-6.72L2.28 9.36l6.86-.6z"/></svg></span>'; }).join("") + '</div>' +
      '<span class="track-dur">' + fmtTime(t.duration) + '</span>';
    // 五星评级：点击设置 1-5 星，再点同级星清除为 0；不触发行选中/播放
    const starsEl = row.querySelector(".track-stars");
    starsEl.addEventListener("click", (e) => {
      e.stopPropagation();
      const starEl = e.target.closest(".star");
      const n = +(starEl && starEl.dataset.n || 0);
      if (!n) return;
      t.rating = (t.rating | 0) === n ? 0 : n;
      starsEl.querySelectorAll(".star").forEach((s, idx) => s.classList.toggle("on", idx < t.rating));
      persistTracks();
    });
    starsEl.addEventListener("dblclick", (e) => e.stopPropagation());
    // 喜爱（心形）：点击点亮/取消，粉红色填充；不触发行选中/播放
    const favEl = row.querySelector(".track-fav");
    favEl.addEventListener("click", (e) => {
      e.stopPropagation();
      // 以 favTracks 的当前状态为准翻转，保证临时列表（曲目对象自带 favorite 常为 false）
      // 也能用同一套逻辑点亮/取消。
      const wasFav = isFavorite(t);
      t.favorite = !wasFav;
      favEl.classList.toggle("on", !wasFav);
      // 同步“我喜爱的”独立曲目集并落盘：无论从哪个列表（含不落盘的临时列表）点心，
      // 重启后都不丢失。直接操作，不依赖 persistTracks 的重建路径。
      syncFavFromTracks(t);
      persistFavTracks();
      persistTracks();
    });
    favEl.addEventListener("dblclick", (e) => e.stopPropagation());
    row.addEventListener("click", (e) => selectTrack(i, e));
    row.addEventListener("dblclick", () => playIndex(i));
    row.addEventListener("contextmenu", (e) => {
      e.preventDefault(); e.stopPropagation();
      // 右键曲目不在多选集合内 → 选区重置为该曲；在集合内则保留多选，菜单作用于整个集合
      if (!selTracks.has(t)) { selTracks.clear(); selTracks.add(t); selected = i; updatePlayingMarks(); }
      openCtxMenu(e, i);
    });
    row.addEventListener("dragstart", (e) => {
      dragIndex = i; row.classList.add("dragging"); e.dataTransfer.effectAllowed = "move";
    });
    row.addEventListener("dragover", (e) => {
      if (dragHasFiles(e)) return; // 外部文件：放行，不参与内部排序逻辑
      if (dragGroup) { handleGroupDragOver(e); return; }
      e.preventDefault(); e.dataTransfer.dropEffect = "move";
      queueEl.querySelectorAll(".track").forEach(r => r.classList.remove("drag-over"));
      const insert = computeInsertIdx(e.clientY); // 依据鼠标位置算插入点
      positionLineForIdx(insert);
    });
    row.addEventListener("dragleave", (e) => {
      if (!e.relatedTarget) hideDragLine();
    });
    row.addEventListener("drop", (e) => {
      if (dragHasFiles(e)) return; // 外部文件拖入：放行冒泡，由 Wails files-dropped 处理
      if (dragGroup) { e.stopPropagation(); handleGroupDrop(e); return; }
      if (dragIndex < 0) return;
      e.stopPropagation(); // 仅内部拖动阻断冒泡，防止容器 drop 重复 reorder
      e.preventDefault();
      queueEl.querySelectorAll(".track").forEach(r => r.classList.remove("drag-over", "dragging"));
      hideDragLine();
      reorder(dragIndex, computeInsertIdx(e.clientY));
    });
    row.addEventListener("dragend", () => { row.classList.remove("dragging"); hideDragLine(); dragIndex = -1; });
    queueEl.appendChild(row);
    // 标题/艺术家存在省略号（被截断）时才添加悬浮提示；未截断不提示
    const titleEl = row.querySelector(".track-title");
    const artistEl = row.querySelector(".track-artist");
    if (titleEl.scrollWidth > titleEl.clientWidth) titleEl.title = t.title || t.path;
    if (artistEl.scrollWidth > artistEl.clientWidth) artistEl.title = (t.artist || translate("unknownArtist")) + (t.album ? " — " + t.album : "");
  }
  // 结束最后一组：写入数量
  if (grpCountEl) grpCountEl.textContent = grpCount + " " + translate("grpCountUnit");
  if (preserveScroll) {
    requestAnimationFrame(() => { queueEl.scrollTop = st; });
  } else {
    // 切换列表：不再回补“旧列表”的滚动位置。优先恢复该目标列表上次记住的竖向滚动位置；
    // 无记录时若有正在播放的歌则滚动定位到它，否则回到顶部。
    const saved = listScrollPos[activeListId];
    if (typeof saved === "number") {
      requestAnimationFrame(() => {
        requestAnimationFrame(() => { queueEl.scrollTop = saved; });
      });
    } else if (current >= 0 && current < tracks.length) {
      const row = queueEl.querySelector('.track[data-idx="' + current + '"]');
      if (row) {
        requestAnimationFrame(() => {
          requestAnimationFrame(() => row.scrollIntoView({ block: "center", behavior: "auto" }));
        });
      }
    } else {
      queueEl.scrollTop = 0;
    }
  }
}

// 判断本次拖拽是否为从系统外部拖入文件（外部拖拽的 dataTransfer.types 必含 Files；
// 列表内部拖动没有该类型）。外部文件必须第一时间放行冒泡，交给 Wails files-dropped 处理，
// 绝不受内部拖动状态（dragIndex/dragGroup）影响，否则 stale 状态会永久拦截文件导入。
function dragHasFiles(e) {
  return !!(e.dataTransfer && e.dataTransfer.types && Array.from(e.dataTransfer.types).includes("Files"));
}

function reorder(from, toIdx) {
  if (from === toIdx) return;
  const [moved] = tracks.splice(from, 1);
  // 若目标位置在移除项之后，需先减一
  let insert = toIdx;
  if (from < toIdx) insert = toIdx - 1;
  tracks.splice(Math.max(0, insert), 0, moved);
  // 修正 current / selected 指向
  if (current === from) current = tracks.indexOf(moved);
  else if (from < current && current <= insert) current--;
  if (selected === from) selected = tracks.indexOf(moved);
  else if (from < selected && selected <= insert) selected--;
  const st = queueEl.scrollTop; // 记住滚动位置，重排后恢复（避免跳到顶部）
  renderQueue();
  requestAnimationFrame(() => { queueEl.scrollTop = st; });
  persistTracks();
}

// ===== 整个分组的拖动排序 =====
let dragGroup = null; // 正在被拖动的分组 {a, b}（tracks 区间，含 a 不含 b）
// 计算以 start 为起点的连续同专辑区间（分组在 tracks 中是连续的）
function groupStartEnd(start) {
  const album = (tracks[start].album || "").trim();
  let end = start + 1;
  while (end < tracks.length && (tracks[end].album || "").trim() === album) end++;
  return { a: start, b: end };
}
// 按鼠标纵坐标计算“插到哪个分组之前”，返回 tracks 索引（某组第一首，或末尾）
function computeGroupInsertIdx(clientY) {
  const heads = Array.from(queueEl.querySelectorAll(".track-group"));
  for (const h of heads) {
    const r = h.getBoundingClientRect();
    if (clientY < r.top + r.height / 2) return parseInt(h.dataset.start, 10);
  }
  return tracks.length;
}
// 整段移动分组 [a,b)，插入到 tracks 的 toIdx（绝对位置）处
function reorderGroup(a, b, toIdx) {
  const len = b - a;
  if (toIdx >= a && toIdx <= b) return; // 拖进自身区间无意义
  // 用对象引用稳健地重定位播放/选中标记
  const curTrack = current >= 0 ? tracks[current] : null;
  const selTrack = selected >= 0 ? tracks[selected] : null;
  const seg = tracks.splice(a, len);
  let insert = toIdx;
  if (a < toIdx) insert = toIdx - len; // 目标在段之后，删除段后需减 len
  tracks.splice(Math.max(0, insert), 0, ...seg);
  current = curTrack ? tracks.indexOf(curTrack) : -1;
  selected = selTrack ? tracks.indexOf(selTrack) : -1;
  const st = queueEl.scrollTop; // 记住滚动位置，重排后恢复（避免跳到顶部）
  renderQueue();
  requestAnimationFrame(() => { queueEl.scrollTop = st; });
  persistTracks();
}
// 拖拽分组经过时的指示 / 放下逻辑（供分组头与曲目行共用）
function handleGroupDragOver(e) {
  e.preventDefault();
  e.dataTransfer.dropEffect = "move";
  queueEl.querySelectorAll(".track-group, .track").forEach(r => r.classList.remove("drag-over"));
  if (!dragGroup) return;
  positionLineForIdx(computeGroupInsertIdx(e.clientY));
}
function handleGroupDrop(e) {
  e.preventDefault();
  queueEl.querySelectorAll(".track-group, .track").forEach(r => r.classList.remove("drag-over", "dragging"));
  hideDragLine();
  if (!dragGroup) return;
  reorderGroup(dragGroup.a, dragGroup.b, computeGroupInsertIdx(e.clientY));
  dragGroup = null;
}

// ===== 彩蛋：雨特效（歌词/歌名含多语言"雨"关键词时在歌词面板启用） =====
// 中日韩等不以空格分词的语言：直接按子串判断
const rainKeywords = [
  // 中文
  "雨", "下雨", "雨天", "大雨", "小雨", "阵雨", "暴雨", "烟雨", "夜雨", "听雨", "梅雨", "春雨", "夏雨", "秋雨", "冬雨", "风雨",
  // 日文
  "レイン",
  // 韩文
  "비",
  // 俄文（西里尔字母无 \b 概念，用子串）
  "дождь"
];
// 拉丁字母语言：按整词匹配，避免 rainbow / drain / regenerate 之类误判
const rainLatinRe = /\b(?:rain(?:y|ing|ed|s|drop|drops|fall|falls|storm|storms)?|showers?|drizzle|downpour|thunderstorm|pluie|pleuvoir|lluvia|regen)\b/i;
// 借喻/惯用语：语境里的「雨/雪」只是比兴，不指天气本身，检测前先整词剔除
const rainIdioms = [
  "风雨之后", "风雨过后", "风雨同舟", "风雨无阻", "风雨兼程", "风风雨雨",
  "经历风雨", "历经风雨", "呼风唤雨", "春风化雨", "腥风血雨", "枪林弹雨",
  "未雨绸缪", "风吹雨打", "满城风雨", "沐雨栉风",
  "雨过天晴", "雨过天青" // 雨已停、天放晴，与“雨天”相反，不触发雨特效
];
// 明确的降水描写（强信号）
const rainStrongRe = /下雨|大雨|小雨|暴雨|阵雨|雷雨|烟雨|夜雨|听雨|春雨|夏雨|秋雨|冬雨|雨滴|雨点|雨声|雨水|雨季|雨夜|雨幕|雨丝|雨帘|落雨|雨落|飘雨/;
// 正文里的日/韩/俄关键词（这些语言不以空格分词）
const rainBodyKeywords = ["レイン", "비", "дождь"];
function stripIdioms(text, list) {
  let s = text;
  for (const p of list) s = s.split(p).join("");
  return s;
}
// 天气词前面紧邻否定词（"不下雨/没有雨"），不视作天气主题
const weatherNegLast = ["不", "没", "无", "未", "别", "非", "不再", "不会", "没有", "未曾", "从未", "全无", "毫无", "未有", "再也不用", "不再有"];
function weatherNegatedAll(text, literals) {
  if (!literals) return false;
  let total = 0, neg = 0;
  for (const lit of literals) {
    let idx = -1;
    while ((idx = text.indexOf(lit, idx + 1)) !== -1) {
      total++;
      const start = Math.max(0, idx - 3);
      const before = text.slice(start, idx);
      if (weatherNegLast.some(n => before.indexOf(n) !== -1)) neg++;
    }
  }
  return total > 0 && neg === total;
}
function detectRain(track, lyricsArr) {
  const title = (track && track.title) || "";
  const body = (lyricsArr || []).map(l => (l && l.text) || "").join("\n");
  const cleanTitle = stripIdioms(title, rainIdioms);
  const cleanBody = stripIdioms(body, rainIdioms);
  // 整首歌词都在否定天气词时跳过
  if (weatherNegatedAll(cleanBody, ["雨"])) return false;
  // 标题命中即触发；标题若在否定则不因标题触发
  if (!weatherNegatedAll(cleanTitle, ["雨"])) {
    if (rainLatinRe.test(cleanTitle)) return true;
    if (rainKeywords.some(kw => cleanTitle.includes(kw))) return true;
  }
  // 2) 正文里明确的降水描写
  if (rainLatinRe.test(cleanBody)) return true;
  if (rainStrongRe.test(cleanBody)) return true;
  if (rainBodyKeywords.some(kw => cleanBody.includes(kw))) return true;
  // 3) 只剩零散单字「雨」时，至少要出现两次才认为在写雨
  const n = (cleanBody.match(/雨/g) || []).length;
  return n >= 2;
}
let rainActive = false, rainSpawnTimer = null, rainUpdateTimer = null;
function stopRain() {
  if (!rainActive) return;
  rainActive = false;
  if (rainSpawnTimer) clearInterval(rainSpawnTimer);
  if (rainUpdateTimer) clearInterval(rainUpdateTimer);
  rainSpawnTimer = null; rainUpdateTimer = null;
  const panel = document.getElementById("panel-lyrics");
  if (panel) panel.classList.remove("rain-on");
  const box = document.getElementById("rainBox");
  if (box) box.innerHTML = "";
}
function startRain() {
  if (rainActive) return;
  const box = document.getElementById("rainBox");
  const panel = document.getElementById("panel-lyrics");
  if (!box || !panel) return;
  rainActive = true;
  panel.classList.add("rain-on");
  // spawn：每 40ms 新增一个雨滴（与参考代码一致）
  rainSpawnTimer = setInterval(() => {
    const drop = document.createElement("div");
    drop.className = "rain-drop";
    drop.style.height = "20px";          // 固定 20px（参考代码）
    drop.style.left = (Math.random() * box.clientWidth) + "px";
    drop.style.top = "0";
    drop.style.opacity = Math.random();
    drop.dataset.race = "0";
    box.appendChild(drop);
  }, 40);
  // update：每 20ms 所有雨滴下落，race++ 累加模拟重力加速（参考代码的 race++）
  rainUpdateTimer = setInterval(() => {
    if (!rainActive) return;
    const h = box.clientHeight;
    const drops = box.children;
    for (let i = drops.length - 1; i >= 0; i--) {
      const d = drops[i];
      let race = parseInt(d.dataset.race, 10);
      race++;
      const y = parseInt(d.style.top, 10) + race;
      if (y > h) { box.removeChild(d); }
      else { d.dataset.race = race; d.style.top = y + "px"; }
    }
  }, 20);
}
// 统一检查天气特效：雨、雪同时命中时不出现任何特效，避免雨雪混杂
function checkWeather() {
  const panel = document.getElementById("panel-lyrics");
  if (!panel || panel.classList.contains("hidden")) { stopRain(); stopSnow(); return; }
  const rainHit = detectRain(playingTrack, lyrics);
  const snowHit = detectSnow(playingTrack, lyrics);
  if (rainHit && snowHit) { stopRain(); stopSnow(); return; }
  if (rainHit) { if (!rainActive) startRain(); } else if (rainActive) stopRain();
  if (snowHit) { if (!snowActive) startSnow(); } else if (snowActive) stopSnow();
}

// ===== 彩蛋：雪特效（歌词/歌名含多语言"雪"关键词时在歌词面板启用） =====
const snowKeywords = [
  // 中文
  "雪", "下雪", "雪花", "雪景", "风雪", "冰雪", "初雪", "大雪", "小雪", "白雪",
  // 日文
  "スノー",
  // 韩文
  "눈",
  // 俄文（西里尔字母无 \b 概念，用子串）
  "снег"
];
// 拉丁字母语言：整词匹配，避免 snowboard / snowman 之类误判
const snowLatinRe = /\b(?:snow(?:y|ing|s|flake|flakes|fall|falls|storm|storms|stormy)?|blizzard|neige|nieve|schnee)\b/i;
// 借喻/惯用语：其中的「雪」只是比兴或形容，不指下雪
const snowIdioms = [
  "雪上加霜", "雪中送炭", "雪白", "雪亮", "雪藏", "雪耻", "昭雪", "洗雪",
  "报仇雪恨", "沉冤得雪", "阳春白雪", "冰雪聪明"
];
// 明确的下雪描写（强信号）
const snowStrongRe = /下雪|大雪|小雪|暴雪|雪花|雪片|雪景|风雪|冰雪|初雪|白雪|雪夜|雪地|雪原|飘雪|落雪|雪落|雪纷飞|飞雪/;
const snowBodyKeywords = ["スノー", "눈", "снег"];
function detectSnow(track, lyricsArr) {
  const title = (track && track.title) || "";
  const body = (lyricsArr || []).map(l => (l && l.text) || "").join("\n");
  const cleanTitle = stripIdioms(title, snowIdioms);
  const cleanBody = stripIdioms(body, snowIdioms);
  // 整首歌词都在否定天气词时跳过
  if (weatherNegatedAll(cleanBody, ["雪"])) return false;
  // 标题命中即触发；标题若在否定则不因标题触发
  if (!weatherNegatedAll(cleanTitle, ["雪"])) {
    if (snowLatinRe.test(cleanTitle)) return true;
    if (snowKeywords.some(kw => cleanTitle.includes(kw))) return true;
  }
  // 2) 正文里明确的下雪描写
  if (snowLatinRe.test(cleanBody)) return true;
  if (snowStrongRe.test(cleanBody)) return true;
  if (snowBodyKeywords.some(kw => cleanBody.includes(kw))) return true;
  // 3) 只剩零散单字「雪」时，至少出现两次才算在写雪
  const n = (cleanBody.match(/雪/g) || []).length;
  return n >= 2;
}
const SNOW_SPEED_MIN = 2.2, SNOW_SPEED_MAX = 3.5;   // 单片下落速度范围（px/帧，更新间隔 30ms）
let snowActive = false, snowSpawnTimer = null, snowUpdateTimer = null;
function stopSnow() {
  if (!snowActive) return;
  snowActive = false;
  if (snowSpawnTimer) clearInterval(snowSpawnTimer);
  if (snowUpdateTimer) clearInterval(snowUpdateTimer);
  snowSpawnTimer = null; snowUpdateTimer = null;
  const panel = document.getElementById("panel-lyrics");
  if (panel) panel.classList.remove("snow-on");
  const box = document.getElementById("snowBox");
  if (box) box.innerHTML = "";
}
function startSnow() {
  if (snowActive) return;
  const box = document.getElementById("snowBox");
  const panel = document.getElementById("panel-lyrics");
  if (!box || !panel) return;
  snowActive = true;
  panel.classList.add("snow-on");
  // spawn：每 90ms 一片雪花
  snowSpawnTimer = setInterval(() => {
    // 大小分布：小雪花多、大雪花少；上限压到 7px，避免大到看出轮廓边界
    const size = 2 + Math.pow(Math.random(), 1.9) * 5; // 2~7px
    const flake = document.createElement("div");
    // 近景稍大的雪花轻微失焦（景深），形状下面随机生成
    flake.className = "snow-flake" + (size >= 5.5 ? " near" : "");
    flake.style.width = size + "px";
    flake.style.height = size + "px";
    // 毛绒质感：一个柔和主团 + 紧贴核心的极淡小绒毛（不飞出去，避免看出并列的圆）
    const layers = [];
    const mx = 50 + (Math.random() * 10 - 5);   // 主团中心轻微偏移，形状不对称
    const my = 50 + (Math.random() * 10 - 5);
    const mainR = 46 + Math.random() * 14;      // 主团衰减半径
    layers.push(
      "radial-gradient(circle at " + mx.toFixed(0) + "% " + my.toFixed(0) + "%, " +
      "rgba(var(--sf),.95) 0%, rgba(var(--sf),.86) 34%, rgba(var(--sf),.48) 56%, rgba(var(--sf),0) " + mainR.toFixed(0) + "%)"
    );
    const fuzz = 1 + (Math.random() * 3 | 0);   // 1~3 簇绒毛
    for (let k = 0; k < fuzz; k++) {
      const ang = Math.random() * Math.PI * 2;
      const dist = 18 + Math.random() * 14;     // 只在主团边缘附近，不外扩
      const fx = 50 + Math.cos(ang) * dist;
      const fy = 50 + Math.sin(ang) * dist;
      const fr = 16 + Math.random() * 14;       // 绒毛很小
      const fa = 0.16 + Math.random() * 0.2;    // 很淡，只做边缘细碎感
      layers.push(
        "radial-gradient(circle at " + fx.toFixed(0) + "% " + fy.toFixed(0) + "%, " +
        "rgba(var(--sf)," + fa.toFixed(2) + ") 0%, rgba(var(--sf),0) " + fr.toFixed(0) + "%)"
      );
    }
    flake.style.backgroundImage = layers.join(", ");
    const baseX = Math.random() * box.clientWidth;
    flake.dataset.size = size.toFixed(2);
    flake.dataset.y = (-size).toFixed(2);
    flake.dataset.baseX = baseX;
    flake.dataset.speed = (SNOW_SPEED_MIN + Math.random() * (SNOW_SPEED_MAX - SNOW_SPEED_MIN)).toFixed(2);
    flake.dataset.amp = (7 + Math.random() * 16).toFixed(1);         // 摇摆振幅 7~23px（更轻）
    flake.dataset.freq = (0.0022 + Math.random() * 0.005).toFixed(4); // 摇摆频率（更缓）
    flake.dataset.phase = (Math.random() * Math.PI * 2).toFixed(3);
    flake.dataset.op = (0.35 + Math.random() * 0.5).toFixed(2);
    flake.dataset.rot = (Math.random() * 360).toFixed(1);
    flake.dataset.rotSpd = (-0.6 + Math.random() * 1.2).toFixed(2);  // 自转速度
    // 翻转：絮状团块只是缓慢地轻微收缩/舒张 + 亮度起伏，周期 5~15 秒
    flake.dataset.flip = (Math.random() * Math.PI * 2).toFixed(3);
    flake.dataset.flipSpd = (0.014 + Math.random() * 0.04).toFixed(4);
    flake.style.transform = "translate3d(" + baseX + "px," + (-size) + "px,0) rotate(" + flake.dataset.rot + "deg)";
    box.appendChild(flake);
  }, 90);
  // update：每 30ms 下落 + sin 摇摆 + 全局风漂移 + 自转 + 明暗闪烁
  snowUpdateTimer = setInterval(() => {
    if (!snowActive) return;
    const h = box.clientHeight;
    const flakes = box.children;
    for (let i = flakes.length - 1; i >= 0; i--) {
      const f = flakes[i];
      const size = parseFloat(f.dataset.size);
      const y = parseFloat(f.dataset.y) + parseFloat(f.dataset.speed);
      if (y > h + size) { box.removeChild(f); continue; }
      const baseX = parseFloat(f.dataset.baseX);
      const amp = parseFloat(f.dataset.amp);
      const freq = parseFloat(f.dataset.freq);
      const phase = parseFloat(f.dataset.phase);
      // 每片独立摆动：主频 + 一个弱二级频，轨迹不规则但各自为政（相位随机错开）
      const sway = Math.sin(y * freq + phase) * amp
                 + Math.sin(y * freq * 2.3 + phase * 1.6) * amp * 0.3;
      const x = baseX + sway;
      const rot = parseFloat(f.dataset.rot) + parseFloat(f.dataset.rotSpd);
      // 翻转：|cos| 1→0→1，片状正面→侧面→正面；侧面压扁且变暗，正面最亮
      const flipA = parseFloat(f.dataset.flip) + parseFloat(f.dataset.flipSpd);
      const face = Math.abs(Math.cos(flipA));        // 0~1，1=正对观察者
      // 絮状团块翻转：横向只轻微收缩（0.72~1），纵向配合一点，亮度随之起伏
      const sx = (0.72 + face * 0.28).toFixed(2);
      const sy = (0.9 + face * 0.1).toFixed(2);
      const light = 0.62 + face * 0.38;
      f.dataset.y = y.toFixed(2);
      f.dataset.rot = rot.toFixed(1);
      f.dataset.flip = flipA.toFixed(3);
      f.style.transform = "translate3d(" + x.toFixed(1) + "px," + y.toFixed(1) + "px,0) rotate(" + rot.toFixed(0) + "deg) scale(" + sx + "," + sy + ")";
      f.style.opacity = (parseFloat(f.dataset.op) * light).toFixed(3);
    }
  }, 30);
}
// ===== 歌词 =====
async function loadLyricsFor(t) {
  const meta = document.getElementById("lyricsMeta");
  const box = document.getElementById("lyrics");
  box.innerHTML = '<div class="lyric-empty">' + translate("lyrLoadingBox") + '</div>';
  meta.textContent = translate("lyrFetching");
  try {
    const res = await Call.ByID(MID.lyrics, t.artist || "", t.title || "", t.lyricPath || "", t.path || "");
    lyrics = res.lines || [];
    lyricsSource = res.source || "none";
    lyricTrack = t;
    if (lyrics.length === 0) {
      box.innerHTML = '<div class="lyric-empty">' + translate("noLyrics") + '</div>';
      meta.textContent = translate("lyrNotFound", { t: t.title || "" });
      checkWeather();
      return;
    }
    box.innerHTML = "";
    lyrics.forEach((l, idx) => {
      const d = document.createElement("div");
      d.className = "lyric-line";
      d.textContent = l.text;
      d.dataset.i = idx;
      box.appendChild(d);
    });
    const srcLabel =
      lyricsSource === "library" ? translate("lyrSrcLibrary") :
      lyricsSource === "embedded" ? translate("lyrSrcEmbedded") :
      lyricsSource === "file" ? translate("lyrSrcFile") :
      lyricsSource === "ease" ? translate("lyrSrcEase") :
      lyricsSource === "qq" ? translate("lyrSrcQQ") :
      lyricsSource === "kugou" ? translate("lyrSrcKugou") :
      lyricsSource === "lrclib" ? translate("lyrSrcLrclib") : "";
    meta.textContent = srcLabel + " — " + (t.title || "") + " / " + (t.artist || "");
    lyricFollow = !!playing; // 新曲目恢复跟随（若正在播放）
    lastLyricIdx = -1; // 新曲目歌词已重建，强制重新对齐
    applyLyricCentering(); // 歌词已重建，重算首尾居中的上下留白
    updateLyrics(Number(document.getElementById("seek").value) * 1000 || 0);
    if (lyrBox.clientHeight > 0) alignLyricsToCurrent(false); // 面板可见时立即定位
    checkWeather();
  } catch (e) {
    box.innerHTML = '<div class="lyric-empty">' + translate("lyrFetchFail") + '</div>';
    checkWeather();
  }
}

function showPanel(name) {
  document.querySelectorAll(".tab").forEach(x => x.classList.toggle("active", x.dataset.panel === name));
  document.querySelectorAll(".panel").forEach(x => x.classList.toggle("hidden", x.id !== "panel-" + name));
}

// lyricFollow: 是否让歌词自动跟随当前唱到的那句。
// 播放时跟随；暂停/停止后解除跟随，允许用户自由上下翻看任意段落，恢复播放后再跟随。
let lyricFollow = true;

// 拖动歌词定位进度的状态（声明提前，供 updateLyrics/setLyricFollow 判断是否正在拖动）
const lyrBox = document.getElementById("lyrics");
const lyrPanelEl = document.getElementById("panel-lyrics");
const lyrSeekLine = document.getElementById("lyricsSeekLine");
let lyrDrag = null; // { startY, lastY, active, prevFollow, idx }
let lyrUiRaf = 0;   // 拖动 UI 统一在下一帧刷新，保证滚动位置与高亮判定同帧
let lyrCenterRaf = 0; // 平滑居中滚动的动画句柄
let lyrNoAutoScroll = false; // 松手那一次抑制自动居中，让画面停在原位置
let lastLyricIdx = -1;       // 上一次自动跟随滚动所处的歌词行；只有该行变化时才滚动
function lyricDragging() { return !!(lyrDrag && lyrDrag.active); }

function setLyricFollow(follow) {
  if (lyricDragging()) return; // 拖动歌词定位时，播放进度推进不得改变跟随/滚动状态
  follow = !!follow;
  if (follow === lyricFollow) return; // 状态未变（如播放中的每次进度推送）不重复处理
  lyricFollow = follow;
  if (follow) {
    // 恢复跟随：立即滚到当前句
    lastLyricIdx = -1; // 强制重新对齐一次
    const cur = Number(document.getElementById("seek").value) * 1000 || 0;
    updateLyrics(cur);
  }
}

function updateLyrics(ms) {
  if (!lyrics.length) return;
  let idx = -1;
  for (let i = 0; i < lyrics.length; i++) {
    if (lyrics[i].time <= ms) idx = i; else break;
  }
  if (idx < 0) return;
  const lines = document.querySelectorAll(".lyric-line");
  lines.forEach((d, i) => d.classList.toggle("active", i === idx));
  // 只在歌词行真正切换时滚动：同一句播放期间不重复居中，避免画面被反复微调
  if (idx >= 0 && lyricFollow && !lyricDragging() && !lyrNoAutoScroll && idx !== lastLyricIdx) {
    if (lines.length > 4) centerLyricLine(idx, "smooth");
  }
  lastLyricIdx = idx;
}

// 把第 idx 行滚动到歌词容器正中。
// 指示线由 CSS top:50% 固定在同一容器的正中，两者参照完全相同。
// 这里用自实现的缓动并在结束时精确赋值，避免浏览器平滑滚动的取整误差。
function centerLyricLine(idx, behavior) {
  const row = lyrBox.querySelectorAll(".lyric-line")[idx];
  if (!row) return;
  const boxRect = lyrBox.getBoundingClientRect();
  const r = row.getBoundingClientRect();
  const max = lyrBox.scrollHeight - lyrBox.clientHeight;
  const target = Math.max(0, Math.min(
    lyrBox.scrollTop + (r.top + r.height / 2 - (boxRect.top + boxRect.height / 2)), max));
  if (lyrCenterRaf) { cancelAnimationFrame(lyrCenterRaf); lyrCenterRaf = 0; }
  if (behavior !== "smooth") { lyrBox.scrollTop = target; return; }
  const start = lyrBox.scrollTop;
  const delta = target - start;
  if (Math.abs(delta) < 1) { lyrBox.scrollTop = target; return; }
  const dur = 240, t0 = performance.now();
  const step = (t) => {
    const k = Math.min(1, (t - t0) / dur);
    const e = 1 - Math.pow(1 - k, 3); // easeOutCubic
    lyrBox.scrollTop = start + delta * e;
    if (k < 1) {
      lyrCenterRaf = requestAnimationFrame(step);
    } else {
      lyrCenterRaf = 0;
      lyrBox.scrollTop = target; // 收尾精确对齐
    }
  };
  lyrCenterRaf = requestAnimationFrame(step);
}

// 立即把歌词定位到当前播放句（切回歌词页、切歌时调用）。
// 否则要等到播放推进到下一句（可能好几秒）才会触发一次居中。
function alignLyricsToCurrent(smooth) {
  if (!lyrics.length) return;
  if (lyrBox.querySelectorAll(".lyric-line").length === 0) return;
  const ms = Number(document.getElementById("seek").value) * 1000 || 0;
  let idx = 0;
  for (let i = 0; i < lyrics.length; i++) { if (lyrics[i].time <= ms) idx = i; else break; }
  lastLyricIdx = idx;
  centerLyricLine(idx, smooth ? "smooth" : "auto");
}

// ===== 拖动歌词定位进度 =====
// 歌词区正中固定一条封面色指示线；上下拖动歌词内容（像滚动列表），
// 中心线指向哪句就高亮哪句；松开后播放进度跳到该句对应时间点。

// 上下各留约半屏空白，让第一句和最后一句也能滚到歌词区正中。
function applyLyricCentering() {
  const box = document.getElementById("lyrics");
  if (!box) return;
  const lines = box.querySelectorAll(".lyric-line");
  const h = box.clientHeight;
  if (!h || !lines.length) {
    box.style.paddingTop = "";
    box.style.paddingBottom = "";
    return;
  }
  const padTop = Math.max(10, Math.round((h - lines[0].offsetHeight) / 2));
  const padBottom = Math.max(10, Math.round((h - lines[lines.length - 1].offsetHeight) / 2));
  box.style.paddingTop = padTop + "px";
  box.style.paddingBottom = padBottom + "px";
}

// 指示线的位置由 CSS top:50% 固定（与歌词容器同一层），无需按坐标换算。
function positionLyricSeekLine() { lyrSeekLine.style.top = "50%"; }

// 找到位于 clientY 处的歌词行；落在行间空白时取垂直距离最近的一行。
function lyricLineAt(clientY) {
  const lines = lyrBox.querySelectorAll(".lyric-line");
  if (!lines.length) return null;
  let best = -1, bestDist = Infinity;
  for (let i = 0; i < lines.length; i++) {
    const r = lines[i].getBoundingClientRect();
    if (clientY >= r.top && clientY <= r.bottom) return { lines, idx: i };
    const d = clientY < r.top ? r.top - clientY : clientY - r.bottom;
    if (d < bestDist) { bestDist = d; best = i; }
  }
  return best >= 0 ? { lines, idx: best } : null;
}

// 刷新中心线所指的歌词行高亮（线本身不动）。
// 判定点直接取指示线的实际渲染位置（含 transform），确保"线压在哪行，哪行就变色"。
function updateLyricDragUI() {
  const lr = lyrSeekLine.getBoundingClientRect();
  const hit = lyricLineAt(lr.top + lr.height / 2);
  lyrBox.querySelectorAll(".lyric-line.seek-target").forEach(el => el.classList.remove("seek-target"));
  if (hit) hit.lines[hit.idx].classList.add("seek-target");
  lyrDrag.idx = hit ? hit.idx : -1;
}

// 拖动中的滚动与高亮放到同一帧刷新：避免滚动位置尚未更新时按旧位置算高亮，导致错开一行。
function scheduleLyricDragUI() {
  if (lyrUiRaf) return;
  lyrUiRaf = requestAnimationFrame(() => {
    lyrUiRaf = 0;
    if (!lyricDragging()) return;
    positionLyricSeekLine();
    updateLyricDragUI();
  });
}

function endLyricDrag(commit) {
  if (!lyrDrag) return;
  const d = lyrDrag;
  lyrDrag = null;
  if (lyrUiRaf) { cancelAnimationFrame(lyrUiRaf); lyrUiRaf = 0; }
  lyrPanelEl.classList.remove("seeking");
  lyrBox.querySelectorAll(".lyric-line.seek-target").forEach(el => el.classList.remove("seek-target"));
  if (!d.active) return; // 只是单击歌词，不改变进度
  if (commit && d.idx >= 0 && lyrics[d.idx]) {
    const sec = Math.max(0, lyrics[d.idx].time / 1000);
    const seekEl = document.getElementById("seek");
    seekEl.value = sec;
    setSeekFill(sec, parseFloat(seekEl.max) || 1);
    document.getElementById("curTime").textContent = fmtTime(sec);
    if (cdMode && tracks[current] && tracks[current].isCD) Call.ByID(MID.cdSeek, sec);
    else Call.ByID(MID.seek, sec);
  }
  // 松手后把目标行平滑滚到容器正中（与横线同一参照），让放大的歌词正好压在线上。
  // 此前的"下移"是浏览器选择拖拽的自动滚动造成的，已由 pointerdown preventDefault 解决，
  // 这里只做一次单向的平滑居中。
  lyricFollow = d.prevFollow;
  lyrNoAutoScroll = true;
  updateLyrics(Number(document.getElementById("seek").value) * 1000 || 0);
  lyrNoAutoScroll = false;
  if (d.idx >= 0) {
    lastLyricIdx = d.idx; // 已按目标行居中，避免后续重复居中
    centerLyricLine(d.idx, "smooth");
  }
}

lyrBox.addEventListener("pointerdown", (e) => {
  if (e.button !== 0 || !lyrics.length) return;
  // 关键：阻止浏览器把这次按住拖动当成"文本选择拖拽"。
  // 否则会额外触发选择区的边缘自动滚动（autoscroll），与手动滚动叠加，造成画面位移/跳动。
  e.preventDefault();
  if (lyrCenterRaf) { cancelAnimationFrame(lyrCenterRaf); lyrCenterRaf = 0; }
  lyrNoAutoScroll = false;
  lyrDrag = { startY: e.clientY, lastY: e.clientY, active: false, prevFollow: lyricFollow, idx: -1 };
});
document.addEventListener("pointermove", (e) => {
  if (!lyrDrag) return;
  if (!lyrDrag.active) {
    if (Math.abs(e.clientY - lyrDrag.startY) < 5) return; // 未超过阈值，仍视为单击
    lyrDrag.active = true;
    // 进入拖动会统一行高（当前播放行 20px→16px），先记录中心锚点行，加类后补偿滚动，避免内容瞬间跳动
    const boxRect0 = lyrBox.getBoundingClientRect();
    const hit0 = lyricLineAt(boxRect0.top + boxRect0.height / 2);
    const anchorTop = hit0 ? hit0.lines[hit0.idx].getBoundingClientRect().top : 0;
    lyrPanelEl.classList.add("seeking");
    if (hit0) lyrBox.scrollTop += hit0.lines[hit0.idx].getBoundingClientRect().top - anchorTop;
    positionLyricSeekLine();
    lyricFollow = false; // 静默关闭跟随，避免自动滚动与拖动打架
    const sel = window.getSelection && window.getSelection();
    if (sel) sel.removeAllRanges();
  }
  e.preventDefault();
  const dy = e.clientY - lyrDrag.lastY;
  lyrDrag.lastY = e.clientY;
  lyrBox.scrollTop -= dy; // 歌词内容随指针上下滚动，中心线保持不动
  scheduleLyricDragUI();
});
document.addEventListener("pointerup", () => endLyricDrag(true));
document.addEventListener("pointercancel", () => endLyricDrag(false));
window.addEventListener("resize", positionLyricSeekLine);
window.addEventListener("resize", applyLyricCentering);

// ===== 标签页 =====
// 专辑墙：汇总所有列表的专辑，按文件路径去重，网格自适应换行
function renderAlbums() {
  const grid = document.getElementById("albumsGrid");
  if (!grid) return;
  grid.innerHTML = "";
  const seenIds = new Set();
  const albumMap = new Map(); // key -> { name, artist, path, count }
  (playlists || []).forEach(p => {
    if (p.isFolder) return; // “文件夹播放”是临时只读列表，其歌曲不参与专辑墙；要入墙需建永久列表
    (p.tracks || []).forEach(t => {
      const album = (t.album || "").trim();
      if (!album) return; // 无专辑标签不参与专辑墙
      const idKey = t.id != null ? String(t.id) : "";
      if (idKey && seenIds.has(idKey)) return; // 同一曲目跨列表只计一次，用稳定唯一 id
      if (idKey) seenIds.add(idKey);
      const artist = (t.albumArtist || t.artist || "").trim() || "未知艺术家";
      const key = album.toLowerCase() + "|" + artist.toLowerCase();
      const entry = albumMap.get(key);
      if (entry) {
        entry.count++;
      } else {
        albumMap.set(key, { key, name: album, artist, path: t.path, archive: t.archive || "", entry: t.entry || "", count: 1 });
      }
    });
  });
  const albums = Array.from(albumMap.values())
    .sort((a, b) => a.name.localeCompare(b.name, "zh-Hans-CN"));
  albumItems = albums;
  albumPage = 0;
  if (!albums.length) {
    grid.innerHTML = '<div class="empty">暂无专辑</div>';
    updateAlbumPager(0);
    return;
  }
  // 仅当网格可见时才能算出有效宽度 → 每排数量 → 每页数量；隐藏等切换回来再算
  albumCalcLayout();
  renderAlbumPage();
}

// ===== 专辑分页 =====
let albumCols = 6;           // 当前每排专辑数（按 grid 宽度计算）
let albumPerPage = 50;       // 当前每页专辑数 = cols * floor(50/cols)
let albumItems = [];         // 构建好的全部专辑数据（翻页直接切片，不重建）
let albumPage = 0;           // 当前页码（0 基）
let albumPagerBound = false; // 分页条事件是否已绑定（只绑一次）
const ALBUM_PAGE_BASE = 50;  // 分页基准数：取不超过它的最大整行数

// 计算每排专辑数：按 grid 内容宽度 / (卡片最小宽 132 + 列间距 14) 下取整；
// perPage = cols * floor(50/cols)，保证每页为整行数且不超过 50。
function albumCalcLayout() {
  const grid = document.getElementById("albumsGrid");
  if (!grid) return false;
  const w = grid.clientWidth;
  const cardMin = 132, gap = 14;
  const cols = Math.max(1, Math.floor((w + gap) / (cardMin + gap)));
  const perPage = cols * Math.max(1, Math.floor(ALBUM_PAGE_BASE / cols));
  const changed = (cols !== albumCols) || (perPage !== albumPerPage);
  albumCols = cols;
  albumPerPage = perPage;
  return changed;
}

// 更新分页条：显示页码与按钮可用性；仅 1 页或无数据时隐藏整条
function updateAlbumPager(pages) {
  const bar = document.getElementById("albumsPager");
  if (!bar) return;
  if (!albumItems.length || pages <= 1) { bar.classList.add("hidden"); return; }
  bar.classList.remove("hidden");
  document.getElementById("albPagerPrev").disabled = albumPage <= 0;
  document.getElementById("albPagerNext").disabled = albumPage >= pages - 1;
}

// 渲染当前页专辑卡片到 grid（从 albumItems 切片，不重建聚合）
function renderAlbumPage() {
  const grid = document.getElementById("albumsGrid");
  if (!grid) return;
  grid.innerHTML = "";
  if (!albumItems.length) { updateAlbumPager(0); return; }
  const pages = Math.max(1, Math.ceil(albumItems.length / albumPerPage));
  if (albumPage >= pages) albumPage = pages - 1;
  const start = albumPage * albumPerPage;
  const pageAlbums = albumItems.slice(start, start + albumPerPage);
  pageAlbums.forEach(a => {
    const card = document.createElement("div");
    card.className = "album-card";
    card.innerHTML =
      '<div class="album-cover"></div>' +
      '<div class="album-name">' + escapeHtml(a.name) + '</div>' +
      '<div class="album-artist">' + escapeHtml(a.artist) + '</div>';
    grid.appendChild(card);
    // 双击封面：生成/冲掉“专辑播放”列表并切换到播放列表面板
    (function (alb) {
      card.addEventListener("dblclick", () => { ensureAlbumPlaylist(alb); });
      // 单击封面：单选选中态（取消其它已选卡片），发光取正在播放歌曲封面主色
      card.addEventListener("click", () => {
        grid.querySelectorAll(".album-card.selected").forEach(c => {
          c.classList.remove("selected");
          resetCoverGlow(c);
        });
        card.classList.add("selected");
        applyCoverGlow(card);
      });
    })(a);
    const nameEl = card.querySelector(".album-name");
    const artistEl = card.querySelector(".album-artist");
    if (nameEl.scrollWidth > nameEl.clientWidth) nameEl.title = a.name;
    if (artistEl.scrollWidth > artistEl.clientWidth) artistEl.title = a.artist;
    // 异步加载封面（内嵌或同目录 cover.jpg 均可）；加载期间不显示高音谱号占位，
    // 仅当确认无封面时才加 .no-cover 显示谱号（避免闪一下谱号再出封面）
    if (a.path) {
      const coverEl = card.querySelector(".album-cover");
      const img = document.createElement("img");
      img.onerror = () => {
        img.remove();
        if (coverEl && coverEl.isConnected) coverEl.classList.add("no-cover");
      };
      img.src = coverUrl(a);
      coverEl.appendChild(img);
    } else if (card.querySelector(".album-cover")) {
      card.querySelector(".album-cover").classList.add("no-cover");
    }
  });
  updateAlbumPager(pages);
}

// ===== 专辑分页条 =====
// 上一页 / 下一页：翻到对应页并只重渲当前页。网格在面板隐藏时取不到有效宽度，
// 故 resize 时仅在专辑面板可见才重算列数并重渲当前页。
function albumsPanelVisible() {
  const p = document.getElementById("panel-albums");
  return !!p && !p.classList.contains("hidden");
}
function bindAlbumPager() {
  if (albumPagerBound) return;
  albumPagerBound = true;
  const prev = document.getElementById("albPagerPrev");
  const next = document.getElementById("albPagerNext");
  prev.addEventListener("click", () => {
    if (albumPage <= 0) return;
    albumPage--;
    renderAlbumPage();
  });
  next.addEventListener("click", () => {
    const pages = Math.max(1, Math.ceil(albumItems.length / albumPerPage));
    if (albumPage >= pages - 1) return;
    albumPage++;
    renderAlbumPage();
  });
  // 窗口缩放变化 → 每排数量变化 → 每页数量随之调整；仅当专辑面板可见且尺寸稳定时重算
  let _lastW = 0;
  window.addEventListener("resize", () => {
    if (!albumsPanelVisible()) return;
    const w = document.getElementById("albumsGrid").clientWidth;
    if (w === _lastW) return;
    _lastW = w;
    setTimeout(() => { if (albumCalcLayout()) renderAlbumPage(); }, 120);
  });
}
bindAlbumPager();

// 专辑墙重建指纹：由全部列表的曲目集合生成。切换「专辑」标签时不无条件重建（否则每次整墙
// 刷新、重新加载封面会像闪一下），仅当曲目集合发生变化时才重建
let albumsFpCache = null;
function albumsFingerprint() {
  let s = "";
  (playlists || []).forEach(p => (p.tracks || []).forEach(t => { s += (t.id != null ? t.id : t.path) + ","; }));
  return s;
}
// ===== “文件夹”状态 =====
let folders = [];            // [{path,name,children:[{path,enabled}]}] 持久化的文件夹集合
let foldersFpCache = null;   // 文件夹墙的指纹缓存（曲目集变化时才重建，避免每次切面板闪封面）
let folderDetailCache = {};  // { path: {tracks, folders, at} } 扫描详情缓存（会话内）
function foldersFingerprint() { return JSON.stringify(folders); }
document.querySelectorAll(".tab").forEach(tab => {
  tab.addEventListener("click", () => {
    document.querySelectorAll(".tab").forEach(x => x.classList.remove("active"));
    document.querySelectorAll(".panel").forEach(x => x.classList.add("hidden"));
    tab.classList.add("active");
    document.getElementById("panel-" + tab.dataset.panel).classList.remove("hidden");
    stopRain(); // 每次切面板先停雨（切走 lyrics 时省资源；切到 lyrics 时由 checkRain 决定是否重启）
    stopSnow();
    if (tab.dataset.panel === "albums") {
      const fp = albumsFingerprint();
      if (fp !== albumsFpCache) { albumsFpCache = fp; renderAlbums(); }
      else if (albumCalcLayout()) { renderAlbumPage(); } // 窗口缩放改变每排数量时，重渲当前页
    }
    if (tab.dataset.panel === "folders") {
      const fp = foldersFingerprint();
      if (fp !== foldersFpCache) { foldersFpCache = fp; renderFolders(); }
      else if (folderCalcLayout()) { renderFolderPage(); } // 窗口缩放改变每排数量时，重渲当前页
    }
    // 歌词面板从隐藏变为可见后才能拿到真实高度，此时重算首尾居中留白并立即定位到当前句
    if (tab.dataset.panel === "lyrics") {
      applyLyricCentering();
      alignLyricsToCurrent(false);
      checkWeather();
    }
    if (tab.dataset.panel === "stats") { if (window.statsRefresh) window.statsRefresh(); }
  });
});

// ===== 文件夹工具栏 =====
// 工具栏两个视图按钮：文件夹列表（卡片墙）/ 文件夹管理（树形面板）
document.getElementById("btnFolderList").addEventListener("click", closeFolderManage);
document.getElementById("btnFolderManage").addEventListener("click", openFolderManage);
document.getElementById("btnFolderReload").addEventListener("click", reloadFolders);
// 添加文件夹：弹系统文件夹选择对话框，加入集合（默认全子项）
document.getElementById("btnFolderAdd").addEventListener("click", async () => {
  let path = "";
  try { path = (await Call.ByID(MID.pickFolder)) || ""; } catch (_) { path = ""; }
  if (!path) return;
  // 避免重复添加同一路径
  if (folders.some(f => f.path.toLowerCase() === path.toLowerCase())) return;
  folders.push({ path, name: path.split(/[\\/]/).pop() || path, children: [] });
  await saveFolders();
  renderFolderManage();
  renderFolders();
});

// ===== 搜索 =====
const searchBox = document.getElementById("searchBox");
const searchWrap = searchBox.closest(".search-wrap");
function updateSearchClear() {
  searchWrap.classList.toggle("has-value", searchBox.value.length > 0);
}
searchBox.addEventListener("input", () => { renderQueue(); updateSearchClear(); });
document.getElementById("searchClear").addEventListener("click", () => {
  searchBox.value = "";
  updateSearchClear();
  renderQueue();
  searchBox.focus();
});
updateSearchClear(); // 初始化（如 rememberPlay 恢复的曲目触发过搜索）

// ===== 播放模式（循环 + 随机合并，随机也是循环的一种）=====
// 依次切换：顺序播放 → 列表循环 → 单曲循环 → 随机播放 → 回到顺序播放
const modeOrder = ["off", "all", "one", "shuffle"];
const modeTitleKey = { off: "modeOff", all: "modeAll", one: "modeOne", shuffle: "modeShuffle" };
function applyPlayMode() {
  const btn = document.getElementById("btnLoop");
  btn.dataset.mode = playMode;
  btn.title = t(modeTitleKey[playMode] || "modeOff");
}
document.getElementById("btnLoop").addEventListener("click", function () {
  playMode = modeOrder[(modeOrder.indexOf(playMode) + 1) % modeOrder.length];
  applyPlayMode();
});

// ===== 标题栏按钮 =====
document.getElementById("btnMinimize").addEventListener("click", () => Call.ByID(MID.appMin));
document.getElementById("btnMaximize").addEventListener("click", () => Call.ByID(MID.appMax));
document.getElementById("btnClose").addEventListener("click", () => Call.ByID(MID.appClose));

// ===== 播放器按钮 =====
document.getElementById("btnPlay").addEventListener("click", togglePlay);
document.getElementById("btnStop").addEventListener("click", stopPlayback);
function stopPlayback() {
  if (cdMode && tracks[current] && tracks[current].isCD) {
    Call.ByID(MID.cdStop);
    cdStopPoller();
    cdMode = false;
  } else {
    Call.ByID(MID.stop);
  }
  playing = false;
  stopped = true;                    // 播放器已释放，后续需重新 Play
  document.body.classList.remove("playing");
  // 动态唱片封面：按停止时归零并恢复原始状态
  if (coverStyle === "dynamic" || coverStyle === "cassette") dynReset();
  document.getElementById("btnStop").classList.add("active");
  document.getElementById("curTime").textContent = "0:00";
  document.getElementById("seek").value = 0;
  setSeekFill(0, 1);
  updateLyrics(0);
}
const stopBtn = document.getElementById("btnStop");
document.getElementById("btnNext").addEventListener("click", () => next(false));
document.getElementById("btnPrev").addEventListener("click", prev);
document.addEventListener("keydown", (e) => {
  const t = e.target;
  const inInput = t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable);
  if (inInput) return; // 输入控件内不触发全局快捷键（避免搜索空格暂停播放）
  if (e.code === "Space") { e.preventDefault(); togglePlay(); }
  if (e.code === "ArrowRight") next(false);
  if (e.code === "ArrowLeft") prev();
  // Del：从列表移除所有选中的歌曲（支持 Ctrl/Shift 多选）；只读/聚合列表（喜爱、专辑、CD）不可删除
  if (e.code === "Delete" && selTracks.size > 0) {
    const _pa = plActive();
    if (!_pa || _pa.isFav || _pa.isAlbum || _pa.readonly) return;
    removeTracks([...selTracks]);
  }
});

// ===== 文件拖放（Wails 原生拦截外部文件，触发 files-dropped 事件）=====
// 说明：启用 EnableFileDrop 后，外部文件拖放由 Wails 原生处理，
// 并触发 "files-dropped" 事件，event.data.files 为路径数组。
// （HTML5 drop 事件不会携带真实文件，因此不在此处理。）
document.body.setAttribute("data-file-drop-target", "");

async function addLocalPaths(files) {
  const paths = [];
  for (const f of files) paths.push(f.path);
  if (!paths.length) return;
  await doAddPaths(paths);
}

// ===== 初始化 =====
async function init() {
  try {
    const mod = await import('/wails/runtime.js');
    Call = mod.Call;
    Events = mod.Events;
    Dialogs = mod.Dialogs;

    // 播放统计：在 Call 就绪后加载，启动即预载（若上次停留在“播放统计”面板则立即可见）。
    // refreshStats 定义在事件绑定作用域内，通过 window 全局入口安全调用，避免跨作用域 ReferenceError 中断初始化。
    try { window.statsRefresh && window.statsRefresh(); } catch (_) {}

    // 尽早绑定后端事件（mp3-export-progress 等）。必须放在任何可能 await/抛错的
    // 初始化（getSettings/saveAllSettings/loadSaved/restoreLastPlay）之前，确保
    // 即使这些步骤中断，导出进度事件也一定被响应，避免“没播放过就收不到进度”的问题。
    bindBackendEvents();

    // 事件委托（独立于事件绑定作用域，确保即使绑定被中断，切到“播放统计”面板仍能强制刷新数据）。
    // 只在面板变为可见时刷新（点击后若面板可见且 600ms 内未刷过），避免每次点击都重拉。
    let lastStatsRefreshTs = 0;
    document.addEventListener("click", () => {
      const p = document.getElementById("panel-stats");
      if (p && !p.classList.contains("hidden")) {
        const now = Date.now();
        if (now - lastStatsRefreshTs > 600) {
          lastStatsRefreshTs = now;
          try { window.statsRefresh && window.statsRefresh(); } catch (_) {}
        }
      }
    });

    // 优先从 config.json 加载；未初始化的字段保留 localStorage 老值（迁移老用户）
    try {
      const cfg = await Call.ByID(MID.getSettings);
      if (cfg) {
        if (cfg.waveStyle) waveStyle = cfg.waveStyle;
        if (typeof cfg.autoPlay === "boolean" && cfg.autoPlay !== false) autoPlay = cfg.autoPlay;
        if (typeof cfg.rememberPlay === "boolean") rememberPlay = cfg.rememberPlay;
        if (cfg.theme === "light" || cfg.theme === "dark") applyUIMode(cfg.theme);
        // 同步语言下拉选中值
        const _sl = document.getElementById("setLang"); if (_sl) _sl.value = uiLang;
        applyLocale();
        // 启动时通知后端当前语言，按用户本地语言重建系统托盘右键菜单文案
        if (typeof Call !== "undefined" && Call && MID.setLang) { try { Call.ByID(MID.setLang, uiLang); } catch (_) {} }
        if (cfg.leftWidth > 0 && cfg.leftWidth !== 40) {
          currentLeftW = cfg.leftWidth;
        }
        // 音量持久化恢复（0..1），并同步音量滑条 UI
        if (typeof cfg.volume === "number" && cfg.volume > 0 && cfg.volume <= 1) {
          currentVolume = cfg.volume;
          const vol = document.getElementById("vol");
          if (vol) {
            const pct = Math.round(currentVolume * 100);
            vol.value = pct;
            vol.style.setProperty("--val", pct + "%");
          }
        }
        // 关键：启动时把 currentVolume（已从配置恢复，或默认 0.8）真正应用给音频引擎，
        // 否则引擎保持后端默认（最大）音量，仅 UI 图标显示保存位置，导致“启动即最大声、
        // 点 +/- 才恢复”。无论 cfg.volume 是否有效都应应用，避免缺失时引擎用最大声。
        try { Call.ByID(MID.setVolume, currentVolume); } catch (_) {}
        if (Array.isArray(cfg.fxEQ) && cfg.fxEQ.length === 10 && cfg.fxEQ.some(v => v !== 0)) fxEQ = cfg.fxEQ.slice();
        syncPresetDisplay(); // 恢复预设下拉框显示，避免值还在却显示"自定义"
        if (cfg.fxTone && typeof cfg.fxTone === "object") {
          if (cfg.fxTone.bass || cfg.fxTone.mid || cfg.fxTone.treble || cfg.fxTone.pitch) {
            TONE.bass = cfg.fxTone.bass ?? 0;
            TONE.mid = cfg.fxTone.mid ?? 0;
            TONE.treble = cfg.fxTone.treble ?? 0;
            TONE.pitch = cfg.fxTone.pitch ?? 0;
          }
          if (cfg.fxTone.speed && cfg.fxTone.speed !== 1.0) TONE.speed = cfg.fxTone.speed;
        }
        if (typeof cfg.fxEqMode === "boolean" && cfg.fxEqMode !== false) {
          eqModeToggle.checked = cfg.fxEqMode;
          applyEQModeUI(cfg.fxEqMode);
        }
        if (typeof cfg.outputSampleRate === "number") outputSampleRate = cfg.outputSampleRate;
        if (cfg.audioBufferMs === 100 || cfg.audioBufferMs === 300 || cfg.audioBufferMs === 600) {
          audioBufferMs = cfg.audioBufferMs;
          try { localStorage.setItem("orin.audioBufferMs", String(audioBufferMs)); } catch (_) {}
        }
        if (typeof cfg.cueLrcEncoding === "string" && cfg.cueLrcEncoding) {
          cueLrcEncoding = cfg.cueLrcEncoding;
          try { localStorage.setItem("orin.cueLrcEncoding", cueLrcEncoding); } catch (_) {}
        }
        // 把最终确定的值落盘到 config.json + localStorage
        saveAllSettings();

        // 左宽度单独同步 UI（因为 getSettings 可能跳过了 40 默认值的覆盖）
        document.documentElement.style.setProperty("--left-w", currentLeftW + "%");
        document.getElementById("setLeftWidth").value = currentLeftW;
        document.getElementById("setLeftVal").textContent = currentLeftW + "%";
      }
    } catch (_) { /* config.json 可能不存在，已由 localStorage fallback */ }

    // 初始化播放模式按钮显示
    applyPlayMode();

    // 同步音效设置到后端（启动时已从 localStorage 恢复到内存/UI）
    Call.ByID(MID.setEQMode, eqModeToggle.checked);
    applyEq();
    applyTone();
    applySpeed();
    applyPitch();

    // 监听 Wails 原生文件拖放事件
    if (Events && Events.On) {
      Events.On("files-dropped", (ev) => {
        const data = (ev && ev.data) || {};
        const files = data.files || [];
        if (files.length) doAddPaths(files);
      });
    }

    // 外部文件拖动：拖到列表容器之外（侧栏/工具栏/空白区）时复位插入点，
    // 确保 drop 到“非歌曲列表”区域时是追加到末尾，而非沿用上一个随机插入点
    document.addEventListener("dragover", (e) => {
      if (!dragHasFiles(e)) return; // 仅外部文件
      const t = e.target;
      if (!queueEl || !t || t.nodeType !== 1 || (queueEl !== t && !queueEl.contains(t))) {
        pendingInsertIdx = -1;
        hideDragLine();
      }
    }, true);

    // 版本
    Call.ByID(MID.appVer).then(v => { document.title = "Orin " + v; }).catch(() => {});

    // 恢复上次保存的播放列表
    await loadSaved();

    // 恢复上次播放的曲目与进度（仅"记住上次播放状态"开启时）；
    // 恢复失败且开了自动播放时，回退播放列表第一首
    const restored = await restoreLastPlay();
    if (!restored && autoPlay && current < 0 && tracks.length) playIndex(0);

    // 初始化音频频谱分析
    initAudioAnalyser();

    resizeWave();
    window.addEventListener("resize", () => { resizeWave(); clockResize(); });
    requestAnimationFrame(drawWave); // 时钟封面：刻度跳动 + 时分秒针，非常驻时内部分支提前返回

    // 启动时应用上次保存的界面整体缩放档位（小/中/大）
    Call.ByID(MID.getWinSize).then((size) => applyUiScale(size || "medium")).catch(() => {});

    // 启动时若正在播放，自动载入歌词
    if (current >= 0 && tracks[current]) loadLyricsFor(tracks[current]);
  } catch (e) {
    jsLog("init failed: " + (e && e.message ? e.message : String(e))); // 静默落盘，便于日后定位启动期故障
    console.error("init failed", e);
  }
}

async function doAddPaths(paths) {
  try {
    if (!playlists.length) ensurePlaylistDefault();
    const active = plActive();
    // “我喜爱的”为聚合只读列表，不能直接添加歌曲
    if (active && active.isFav) { notify(t("notifyFavAdd")); return; }
    // “专辑播放”为聚合只读列表，也不允许手动添加（单曲/目录/拖放均不可）
    if (active && active.isAlbum) { notify(t("notifyAlbumAdd")); return; }
    // “文件夹播放”为临时聚合只读列表，同样不允许手动添加
    if (active && active.isFolder) { notify(t("notifyAlbumAdd")); return; }
    // 只读列表（如CD）不可增删：自动新建一个普通列表再加入
    if (plIsReadonly()) plNew();
    // 添加/打开路径会触发压缩包扫描物化（xz/tar 等大整轨较慢）→ 期间显示“正在加载…”遮罩
    const needLoading = paths.some(p => /\.(zip|7z|rar|tar|tgz|bz2|xz|zst|gz)(\.cue)?$/i.test(p));
    if (needLoading) showLoading();
    let added;
    try {
      added = await Call.ByID(MID.open, paths);
    } finally {
      hideLoading();
    }
    if (added && added.length) {
      // 若用户把文件拖到列表中间，则插入到该位置而非末尾
      const insertAt = (pendingInsertIdx >= 0 && pendingInsertIdx <= tracks.length) ? pendingInsertIdx : tracks.length;
      pendingInsertIdx = -1; // 用后即复位
      const before = tracks.slice(0, insertAt);
      const after = tracks.slice(insertAt);
      const playingTrack = (current >= 0 && current < tracks.length) ? tracks[current] : null;
      tracks = before.concat(added, after);
      commitTracks(); // 写回激活列表
      renderPlaylistTabs(); // 若因只读列表新建了列表，需刷新标签栏
      // 修正当前播放项索引（对象重定位）
      if (playingTrack) current = tracks.indexOf(playingTrack);
      renderQueue();
      requestAnimationFrame(() => {
        requestAnimationFrame(() => {
          if (insertAt >= tracks.length - 1) queueEl.scrollTop = queueEl.scrollHeight;
          else scrollTracksToIndex(insertAt);
        });
      }); // 滚动到新添加曲目位置，让用户看到
      await persistTracks(); // 等保存完成，避免关闭窗口时丢失
      // 注释：添加文件后不自动播放（自动播放仅用于“打开软件时”加载已保存列表）
    }
  } catch (e) {
    console.error("open failed", e);
  }
}

// 滚动到指定 tracks 索引所在行（用于添加歌曲后让用户看到已加入的位置）
function scrollTracksToIndex(targetIdx) {
  if (!queueEl || isNaN(targetIdx) || targetIdx < 0) return;
  const row = Array.from(queueEl.querySelectorAll(".track")).find(r => Number(r.dataset.idx) === targetIdx);
  if (row) row.scrollIntoView({ block: "nearest" });
}

// ===== 播放列表持久化 =====
function persistTracks() {
  if (!playlists.length) ensurePlaylistDefault();
  commitTracks(); // 把当前激活列表的 tracks 写回，再整体落盘
  // 先捕获“我喜爱的”当前顺序（含本次拖拽，fav.tracks 已被 reorder 就地修改），
  // 再交给 rebuildFavList 用于排序，单独落盘到 fav.json。
  const fav = playlists.find(p => p.isFav);
  if (fav) {
    fav.favOrder = (fav.tracks || []).map(t => String(t.id));
    Call.ByID(MID.saveFavOrder, fav.favOrder).catch((e) => {
      console.error("save fav order failed", e);
    });
  }
  const r = Call.ByID(MID.saveLib, playlists).catch((e) => {
    console.error("save failed", e);
  });
  rebuildFavList(); // 同步“我喜爱的”聚合内容（Go 端跳过 readonly，喜爱列表本身不入库）
  // 同步“专辑播放”聚合内容：其它列表曲目变动时自动联动（go 端跳过 readonly，不落盘）
  const alb = albumPlay();
  if (alb) { alb.albumOrder = (alb.tracks || []).map(t => String(t.id)); rebuildAlbumList(); }
  return r;
}
async function loadSaved() {
  try {
    const saved = await Call.ByID(MID.loadLib);
    if (saved && saved.length) {
      playlists = saved;
      ensureFavList();      // “我喜爱的”虚拟列表置于最左（不落盘，重新构建）
      normalizeDefaultList(); // “默认列表”放在喜爱列表右侧
      // 读入独立落盘的“我喜爱的”完整曲目集（覆盖从临时列表点的心，重启不丢）
      try {
        favTracks = (await Call.ByID(MID.loadFavTracks)) || [];
      } catch (e) { favTracks = []; }
      if (!Array.isArray(favTracks)) favTracks = [];
      // 迁移：旧版本红心存在源列表曲目上（favtracks.json 尚不存在/为空时），
      // 一次性把源列表中的红心吸收进独立集合并落盘，之后以 favTracks 为准。
      if (!favTracks.length) {
        let seeded = false;
        playlists.forEach(p => {
          if (p.isFav) return;
          (p.tracks || []).forEach(t => { if (t.favorite) { syncFavFromTracks(t); seeded = true; } });
        });
        if (seeded) persistFavTracks();
      }
      await loadFavOrder(); // 读入独立落盘的“我喜爱的”手排顺序（触发 rebuildFavList）
      // 启动默认显示“默认列表”（而非喜爱列表）
      const def = playlists.find(p => p.protected) || playlists.find(p => p.id === "default") || playlists[1] || playlists[0];
      activeListId = def.id;
      // 先让全局 tracks 指向目标列表，避免 commitTracks 用空数组覆盖已加载数据
      tracks = plActive().tracks;
      switchPlaylist(activeListId, { silent: true, noCommit: true });
      renderPlaylistTabs();
      // 记住播放状态开启时由 restoreLastPlay 决定是否自动播放，这里不抢先播第一首
      if (current < 0 && tracks.length && autoPlay && !rememberPlay) playIndex(0);
    } else {
      ensurePlaylistDefault();
    }
    await loadFolders();  // 读入独立落盘的“文件夹”集合（不受播放列表影响）
  } catch (e) { ensurePlaylistDefault(); try { await loadFolders(); } catch (_) {} }
}

// 确保至少存在一个普通列表
function ensurePlaylistDefault() {
  if (!playlists.length) {
    playlists = [];
    ensureFavList(); // 喜爱列表置于最左
    const def = { id: "default", name: "默认列表", readonly: false, protected: true, tracks: [] };
    playlists.splice(1, 0, def); // 放在喜爱列表之后
    activeListId = "default";
    switchPlaylist("default", { silent: true, noCommit: true });
    renderPlaylistTabs();
  }
}

// 保证存在“我喜爱的”虚拟列表（isFav），始终位于最左（默认列表左侧）。
// 它是只读聚合列表：内容来自其他所有列表中 favorite=true 的歌曲，不落盘（Go 端跳过 readonly）。
function ensureFavList() {
  let fav = playlists.find(p => p.isFav);
  if (!fav) {
    fav = { id: "fav", name: "我喜爱的", readonly: true, isFav: true, virtual: true, favOrder: [], tracks: [] };
    playlists.unshift(fav);
  } else if (playlists.indexOf(fav) !== 0) {
    playlists.splice(playlists.indexOf(fav), 1);
    playlists.unshift(fav);
  }
  if (!Array.isArray(fav.favOrder)) fav.favOrder = [];
  rebuildFavList();
  return fav;
}

// 从独立 fav.json 读回“我喜爱的”手排顺序并据此重排聚合内容。
async function loadFavOrder() {
  const fav = playlists.find(p => p.isFav);
  if (!fav) return;
  let order = [];
  try {
    order = (await Call.ByID(MID.loadFavOrder)) || [];
  } catch (e) { order = []; }
  if (!Array.isArray(order)) order = [];
  fav.favOrder = order;
  rebuildFavList();
}

// 重建“我喜爱的”列表。来源以独立持久化的完整曲目集 favTracks 为准（能覆盖从
// 临时列表——专辑/文件夹播放，readonly 不落盘——点的心），并吸收源列表中仍标记
// 红心但尚未收录的（兼容旧数据）；顺序优先按 favOrder，其余按来源顺序追加。
function rebuildFavList() {
  const fav = playlists.find(p => p.isFav);
  if (!fav) return;
  if (!Array.isArray(fav.favOrder)) fav.favOrder = [];
  const byId = new Map();
  const order = [];
  const seen = new Set();
  const add = (t) => {
    const k = t.id != null ? String(t.id) : (t.path || "");
    if (!k || seen.has(k)) return;
    seen.add(k); order.push(t); byId.set(k, t);
  };
  (favTracks || []).forEach(add);
  playlists.forEach(p => {
    if (p.isFav) return;
    (p.tracks || []).forEach(t => { if (t.favorite) add(t); });
  });
  // 已保存的手排顺序中仍存在的曲目，按保存顺序优先
  const kept = [];
  const keptKeys = new Set();
  fav.favOrder.forEach(k => {
    const t = byId.get(k);
    if (t) { kept.push(t); keptKeys.add(k); }
  });
  // 新点亮红心（不在保存顺序里）的曲目按来源顺序追加
  const keyOf = (t) => t.id != null ? String(t.id) : (t.path || "");
  const extras = order.filter(t => !keptKeys.has(keyOf(t)));
  fav.tracks = kept.concat(extras);
  fav.favOrder = fav.tracks.map(t => String(t.id)); // 回写当前顺序
  // 当前正显示喜爱列表时同步全局 tracks/视图（撤消红心后移除，并防止越界）
  if (plActive() && plActive().id === fav.id) {
    if (current >= fav.tracks.length) current = -1;
    if (selected >= fav.tracks.length) selected = -1;
    selTracks.clear(); collapsedGroups.clear();
    tracks = fav.tracks; viewTracks = fav.tracks;
    renderQueue();
  }
}

// 判断某曲目是否为“我喜爱的”：以本对象标记为主，同时按 id 匹配独立持久化的
// favTracks——这样从临时列表（专辑/文件夹播放，曲目对象重建不带 favorite 标记）
// 也能正确渲染已点过的心，且可据此翻转红心状态。
function favKey(x) { return x && x.id != null ? String(x.id) : (x && x.path ? x.path : ""); }
function isFavorite(t) {
  if (t && t.favorite) return true;
  const k = favKey(t);
  return !!k && !!favTracks && favTracks.some(x => favKey(x) === k);
}
// 把某一首曲目的红心状态同步进独立的“我喜爱的”完整曲目集 favTracks
function syncFavFromTracks(t) {
  if (!Array.isArray(favTracks)) favTracks = [];
  const keyOf = (x) => x.id != null ? String(x.id) : (x.path || "");
  const k = keyOf(t);
  const i = favTracks.findIndex(x => keyOf(x) === k);
  if (t.favorite) {
    if (i >= 0) favTracks[i] = t; // 用最新元数据覆盖
    else favTracks.push(t);
  } else if (i >= 0) {
    favTracks.splice(i, 1);
  }
}

// 持久化“我喜爱的”完整曲目集（favtracks.json），供重启后重建，不依赖源列表是否落盘
function persistFavTracks() {
  try {
    Call.ByID(MID.saveFavTracks, favTracks || []).catch((e) => {
      console.error("save fav tracks failed", e);
    });
  } catch (_) {}
}

// 保证“默认列表”始终存在且位于第一个普通标签（喜爱列表右侧）：
// 它允许清空/添加歌曲，但禁止改名与删除（protected）。
function normalizeDefaultList() {
  let def = playlists.find(p => p.protected) || playlists.find(p => p.id === "default");
  if (!def) {
    // 没有默认列表：优先把第一个普通列表提升为默认，保留其曲目
    def = playlists.find(p => !p.readonly && !p.isFav);
  }
  const favIdx = playlists.findIndex(p => p.isFav);
  const base = favIdx >= 0 ? favIdx + 1 : 0; // 默认列表放在“我喜爱的”右侧
  if (!def) {
    def = { id: "default", name: "默认列表", readonly: false, protected: true, tracks: [] };
    playlists.splice(base, 0, def);
  } else {
    def.readonly = false;
    def.protected = true;
    def.name = "默认列表";
    const i = playlists.indexOf(def);
    if (i > base) { playlists.splice(i, 1); playlists.splice(base, 0, def); }
  }
}

// ===== “专辑播放”虚拟列表 =====
// 单例临时聚合列表：双击专辑页封面创建，内容来自其它列表中属于该专辑的歌曲，
// 不落盘（下次启动即消失）。支持拖拽排序（会话内顺序）与手动删除（会话内隐藏集），
// 其它列表曲目变动时自动联动。
const ALBUM_PL_ID = "albumplay";
function albumPlay() { return playlists.find(p => p.isAlbum) || null; }

// 聚合除专辑列表自身与“我喜爱的”之外，所有列表中属于目标专辑(albumKey)的曲目，
// 并按文件路径去重；排除用户手动删除的曲目；顺序优先按 albumOrder 再按源顺序。
function albumSourceTracks(albumKey) {
  const seen = new Set();
  const order = [];
  (playlists || []).forEach(p => {
    if (p.isFav || p.isAlbum || p.isFolder) return;
    (p.tracks || []).forEach(t => {
      const key = ((t.album || "").trim().toLowerCase() + "|" + ((t.albumArtist || t.artist || "").trim() || "未知艺术家").toLowerCase());
      if (key !== albumKey) return;
      const idKey = t.id != null ? String(t.id) : "";
      if (idKey && seen.has(idKey)) return; // 同一曲目跨列表只计一次，用稳定唯一 id
      if (idKey) seen.add(idKey);
      order.push(t);
    });
  });
  return order;
}

// 重建“专辑播放”内容：汇总源曲目 → 剔除已手动删除 → 按 albumOrder 排序 → 回写顺序。
function rebuildAlbumList() {
  const alb = albumPlay();
  if (!alb) return;
  if (!Array.isArray(alb.albumOrder)) alb.albumOrder = [];
  if (!(alb.albumRemoved instanceof Set)) alb.albumRemoved = new Set();
  const src = albumSourceTracks(alb.albumKey);
  const removedId = (k) => alb.albumRemoved.has(String(k));
  const kept = [];
  const keptKeys = new Set();
  alb.albumOrder.forEach(k => {
    const t = src.find(x => String(x.id) === String(k));
    if (t) { kept.push(t); keptKeys.add(String(k)); }
  });
  const extras = src.filter(t => !keptKeys.has(String(t.id)));
  const merged = kept.concat(extras).filter(t => !removedId(t.id));
  if (alb.tracks.length !== merged.length || alb.tracks.some((t, i) => t !== merged[i])) {
    alb.tracks = merged;
    alb.albumOrder = merged.map(t => String(t.id));
  }
  // 当前正显示专辑列表时同步全局视图（防止越界）
  if (plActive() && plActive().id === alb.id) {
    if (current >= alb.tracks.length) current = -1;
    if (selected >= alb.tracks.length) selected = -1;
    selTracks.clear(); collapsedGroups.clear();
    tracks = alb.tracks; viewTracks = alb.tracks;
    renderQueue();
  }
}

// 创建/复位单例“专辑播放”列表并切换到它、切换到播放列表面板。
// 每次双击专辑封面都会用该专辑曲目“重新加载”：不管是否同一专辑，
// 都清空之前的顺序与手动删除集，保证来源列表变更后能重新聚合全部歌曲。
function ensureAlbumPlaylist(album) {
  if (!album || !album.key) return null;
  let alb = albumPlay();
  if (!alb) {
    alb = { id: ALBUM_PL_ID, name: "专辑播放", readonly: true, isAlbum: true, virtual: true,
            albumKey: album.key, albumName: album.name, albumArtist: album.artist,
            albumOrder: [], albumRemoved: new Set(), tracks: [] };
    const defIdx = playlists.findIndex(p => p.protected);
    const ins = defIdx >= 0 ? defIdx + 1 : playlists.length;
    playlists.splice(ins, 0, alb);
  } else {
    // 已存在：一律用当前专辑重新加载，清空顺序与删除集（即使双击原专辑也重载）
    alb.albumKey = album.key;
    alb.albumName = album.name;
    alb.albumArtist = album.artist;
    alb.albumOrder = [];
    alb.albumRemoved = new Set();
  }
  rebuildAlbumList();
  switchPlaylist(alb.id);
  // 界面切到“播放列表”面板，让用户看到刚生成的专辑播放列表
  document.querySelectorAll(".tab").forEach(x => x.classList.remove("active"));
  document.querySelectorAll(".panel").forEach(x => x.classList.add("hidden"));
  document.getElementById("panel-list").classList.remove("hidden");
  const listTab = document.querySelector('.tab[data-panel="list"]');
  if (listTab) listTab.classList.add("active");
  renderPlaylistTabs();
  return alb;
}

// 标记专辑播放列表中的曲目为“手动删除”（会话内隐藏，源列表不受影响）。
function markAlbumRemoved(alb, tracksToRemove) {
  if (!alb) return;
  if (!(alb.albumRemoved instanceof Set)) alb.albumRemoved = new Set();
  tracksToRemove.forEach(t => { if (t && t.id != null) alb.albumRemoved.add(String(t.id)); });
}

// ===== “文件夹”功能 =====
// 右侧栏“文件夹”标签：显示用户添加的文件夹卡片墙（类似专辑墙，不分层次）。
// 双击文件夹 → 生成临时的“文件夹播放”只读虚拟列表播放其歌曲（不落盘，重启消失）。
// 文件集合（含子项勾选）持久化到 folders.json。

// 持久化文件夹集合。注意：这里不再无条件清空扫描缓存——
// 只有添加文件夹 / 勾选变化 / 删除 / 点“重新扫描”才会决定性地失效并重扫对应目录，
// 从而启动与切换面板都直接复用持久化索引，实现快速显示。
async function saveFolders() {
  folderScheduleRender();
  try { await Call.ByID(MID.saveFolders, folders || []); } catch (_) {}
}

// 读回文件夹集合
async function loadFolders() {
  let arr = [];
  try { arr = (await Call.ByID(MID.loadFolders)) || []; } catch (e) { arr = []; }
  folders = Array.isArray(arr) ? arr : [];
  // 去掉不再存在的目录
  const prev = folders;
  folders = folders.filter(f => f && f.path);
  if (prev.length !== folders.length) saveFolders(); // 顺手清理失效项
  // 加载持久化的扫描索引：启动时直接读上次扫描结果，避免每次打开软件全量重扫。
  // 只有添加文件夹 / 勾选变化 / 点“重新扫描”才需要重新扫描（见对应处的缓存处理）。
  let idx = {};
  try { idx = (await Call.ByID(MID.loadFolderIndex)) || {}; } catch (e) { idx = {}; }
  folderDetailCache = {};
  for (const k in idx) {
    const e = idx[k];
    if (e && Array.isArray(e.tracks)) {
      folderDetailCache[k] = { tracks: e.tracks, tree: e.tree || null, at: Date.now() };
    }
  }
}

// 扫描一个文件夹的详情（递归曲目 + 目录树）。优先复用缓存（会话内 + 上次启动
// 持久化的索引），未命中才扫描；扫描结果同时写缓存并落盘，供下次启动直接加载。
async function scanFolderDetail(path) {
  const hit = folderDetailCache[path];
  if (hit) return hit; // 命中缓存：启动恢复的索引或本次已扫描的都不再重扫
  let res = { tracks: [], tree: null };
  try { res = (await Call.ByID(MID.scanFolderDetail, path)) || res; } catch (_) {}
  if (!Array.isArray(res.tracks)) res.tracks = [];
  if (!res.tree || typeof res.tree !== "object") res.tree = null;
  const out = { tracks: res.tracks, tree: res.tree, at: Date.now() };
  folderDetailCache[path] = out;
  scheduleSaveFolderIndex();
  return out;
}

// 把当前扫描索引落盘（防抖，避免连续扫描时重复写盘）。
let _idxSaveT = null;
function scheduleSaveFolderIndex() {
  if (_idxSaveT) return;
  _idxSaveT = setTimeout(async () => {
    _idxSaveT = null;
    const out = {};
    for (const k in folderDetailCache) out[k] = { tracks: folderDetailCache[k].tracks, tree: folderDetailCache[k].tree };
    try { await Call.ByID(MID.saveFolderIndex, out); } catch (_) {}
  }, 300);
}

// 路径归一化（统一分隔符、去掉末尾斜杠、忽略大小写），用于比较
function normPath(p) {
  return String(p || "").replace(/\\/g, "/").replace(/\/+$/, "").toLowerCase();
}
// 取文件所在目录（返回归一化后的路径，与 normPath 结果可直接比较）
function dirOfPath(p) {
  const s = String(p || "").replace(/\\/g, "/");
  const i = s.lastIndexOf("/");
  return i > 0 ? s.slice(0, i) : "";
}
// 展开目录树：收集所有"直接包含音乐"的目录（深度优先，保持层级顺序）
function collectMusicFolders(node, out) {
  if (!node) return out;
  if (node.tracks > 0) out.push(node);
  (node.children || []).forEach(ch => collectMusicFolders(ch, out));
  return out;
}
// 用户显式取消的子文件夹集合
function folderDisabledSet(entry) {
  const set = new Set();
  ((entry && entry.children) || []).forEach(c => { if (!c.enabled) set.add(normPath(c.path)); });
  return set;
}
// 目录本身或其任一父目录被取消 → 视为禁用
function isPathDisabled(path, disabled) {
  if (!disabled.size) return false;
  const n = normPath(path);
  if (disabled.has(n)) return true;
  for (const p of disabled) {
    if (p && n.startsWith(p + "/")) return true;
  }
  return false;
}

// 渲染文件夹卡片墙：递归展开用户添加的根目录，每个"直接包含音乐"的目录各占
// 一张卡片（类似 Poweramp 的文件夹视图）；父目录自身没有曲目就不出现。
// 分页：每页最多 50 个，按当前每排数量（cols）调整为整数倍行数，避免不满排。
//   例：每排 2 → 2*floor(50/2)=50；每排 4 → 4*12=48；每排 7 → 7*7=49。
let foldersRenderSeq = 0;      // 渲染序列号：翻页/重建时使过期的异步扫描结果失效
let folderPage = 0;            // 当前页码（0 基）
let folderCols = 6;            // 当前每排卡片数（按 grid 宽度计算）
let folderPerPage = 50;        // 当前每页卡片数 = cols * floor(50/cols)
let folderItems = [];          // 构建好的全部卡片数据（翻页时直接切片，避免重复扫描）
let folderItemsAll = [];       // 全量卡片数据（过滤前的源，供筛选重建）
let folderFilter = "";         // 文件夹列表筛选关键词（""=不过滤）
const FOLDER_PAGE_BASE = 50;   // 分页基准数：取不超过它的最大整行数
let folderPagerBound = false;  // 分页条事件是否已绑定（只绑一次）

// 计算每排卡片数：按 grid 内容宽度 / (卡片最小宽 126 + 列间距 14) 下取整；
// perPage = cols * floor(50/cols)，保证每页为整行数且不超过 50。
function folderCalcLayout() {
  const grid = document.getElementById("foldersGrid");
  if (!grid) return false;
  const w = grid.clientWidth;
  const cardMin = 126, gap = 14;
  const cols = Math.max(1, Math.floor((w + gap) / (cardMin + gap)));
  const perPage = cols * Math.max(1, Math.floor(FOLDER_PAGE_BASE / cols));
  const changed = (cols !== folderCols) || (perPage !== folderPerPage);
  folderCols = cols;
  folderPerPage = perPage;
  return changed;
}

// 更新分页条：显示页码与按钮可用性；仅 1 页或无数据时隐藏整条
function updateFolderPager(pages) {
  const bar = document.getElementById("foldersPager");
  if (!bar) return;
  if (!folderItems.length || pages <= 1) { bar.classList.add("hidden"); return; }
  bar.classList.remove("hidden");
  document.getElementById("pagerPrev").disabled = folderPage <= 0;
  document.getElementById("pagerNext").disabled = folderPage >= pages - 1;
}

// 全量扫描各根目录并构建全部卡片数据，随后渲染当前页。
// 仅翻页/窗口缩放导致列数变化时，只需重算布局并调用 renderFolderPage()，不重新扫描。
async function renderFolders() {
  const grid = document.getElementById("foldersGrid");
  if (!grid) return;
  const seq = ++foldersRenderSeq;
  grid.innerHTML = "";
  if (!folders || !folders.length) {
    folderItems = [];
    grid.innerHTML = '<div class="empty">' + t("folderEmpty") + '</div>';
    updateFolderPager(0);
    return;
  }
  // 先等所有根目录扫描完，才能知道哪些子目录含音乐
  const details = await Promise.all(folders.map(f => scanFolderDetail(f.path).catch(() => ({ tracks: [], tree: null }))));
  if (seq !== foldersRenderSeq) return; // 期间有更新的渲染请求，丢弃本次
  const seen = new Set();
  const items = [];
  folders.forEach((f, idx) => {
    const res = details[idx] || {};
    const disabled = folderDisabledSet(f);
    const tracksAll = res.tracks || [];
    collectMusicFolders(res.tree, []).forEach(node => {
      if (isPathDisabled(node.path, disabled)) return;
      const key = normPath(node.path);
      if (!key || seen.has(key)) return;
      seen.add(key);
      // 该目录"直接包含"的曲目（不含子目录）
      const dirTracks = tracksAll.filter(tk => normPath(dirOfPath(tk.path)) === key);
      items.push({ path: node.path, name: node.name || f.name || f.path, tracks: dirTracks });
    });
  });
  folderItemsAll = items;
  applyFolderFilterNow();
}

// 依据 folderFilter 对全量 folderItemsAll 过滤，重建 folderItems 并重渲染分页/卡片
function applyFolderFilterNow() {
  const grid = document.getElementById("foldersGrid");
  const kw = folderFilter.trim().toLowerCase();
  folderItems = folderItemsAll.filter(it => !kw || (it.name || "").toLowerCase().includes(kw));
  folderPage = 0;
  if (!folderItems.length) {
    if (grid) grid.innerHTML = '<div class="empty">' + (kw ? t("folderNoMatch") : t("folderNoMusic")) + '</div>';
    updateFolderPager(0);
    return;
  }
  folderCalcLayout();
  renderFolderPage();
  // 若当前在“文件夹管理”视图，同步按关键词过滤其树列表
  const fmp = document.getElementById("folderManagePanel");
  if (fmp && !fmp.classList.contains("hidden")) renderFolderManage();
}
// 文件夹列表筛选：搜索按钮 toggle 搜索条，输入时实时过滤
(function bindFolderFilter() {
  const btn = document.getElementById("btnFolderFilter");
  const inp = document.getElementById("folderSearchInput");
  if (!btn || !inp) return;
  const bar = document.getElementById("folderSearchBar");
  btn.addEventListener("click", () => {
    const open = bar.classList.toggle("open");
    inp.value = "";
    folderFilter = "";
    applyFolderFilterNow();
    if (open) inp.focus();
  });
  inp.addEventListener("input", () => {
    folderFilter = inp.value;
    applyFolderFilterNow();
  });
  inp.addEventListener("keydown", (e) => {
    if (e.key === "Escape") { bar.classList.remove("open"); inp.value = ""; folderFilter = ""; applyFolderFilterNow(); }
  });
  // 点击空白处（非搜索条/非筛选按钮/非搜索到的文件夹卡片）时收起搜索条。
  // 点击文件夹卡片（筛选结果）时不收起：否则第一次 mousedown 就会清空过滤并重渲网格，
  // 在双击的两次点击之间销毁卡片元素，导致双击播放无法触发。
  document.addEventListener("mousedown", (e) => {
    if (!bar.classList.contains("open")) return;
    const btn = document.getElementById("btnFolderFilter");
    if (bar.contains(e.target) || (btn && btn.contains(e.target))) return;
    const grid = document.getElementById("foldersGrid");
    if (grid && grid.contains(e.target)) return;
    closeFolderSearch();
  });
})();
// 收起搜索条并清除过滤：视图切换等场景调用，需要过滤时再点筛选按钮展开
function closeFolderSearch() {
  const bar = document.getElementById("folderSearchBar");
  const inp = document.getElementById("folderSearchInput");
  if (bar && bar.classList.contains("open")) bar.classList.remove("open");
  if (inp) inp.value = "";
  folderFilter = "";
  applyFolderFilterNow();
}

// 文件夹卡片信息行：歌曲数量|总时长|文件类型（例：10 | 42:43 | CUE | WAV  或  9 | 39:15 | MP3）
// 有 CUE 分轨时 CUE 排最前，其后是各音频扩展名（大写），按出现顺序去重。
function folderMeta(tracks) {
  const list = tracks || [];
  let total = 0;
  const exts = [];
  const seen = new Set();
  for (const t of list) {
    total += (t.duration || 0);
    const ext = String(t.path || "").toLowerCase().replace(/^.*\./, "").toUpperCase();
    if (ext && !seen.has(ext)) { seen.add(ext); exts.push(ext); }
  }
  const hasCue = list.some(t => t.cueOffset && t.cueOffset > 0);
  const types = (hasCue ? ["CUE"] : []).concat(exts);
  return list.length + " | " + fmtTime(total) + (types.length ? " | " + types.join(" | ") : "");
}

// 渲染当前页卡片到 grid（从 folderItems 切片，不重新扫描）
function renderFolderPage() {
  const grid = document.getElementById("foldersGrid");
  if (!grid) return;
  const seq = ++foldersRenderSeq;
  grid.innerHTML = "";
  if (!folderItems.length) { updateFolderPager(0); return; }
  const pages = Math.max(1, Math.ceil(folderItems.length / folderPerPage));
  if (folderPage >= pages) folderPage = pages - 1;
  updateFolderPager(pages);
  const start = folderPage * folderPerPage;
  const pageItems = folderItems.slice(start, start + folderPerPage);
  pageItems.forEach((item) => {
    const card = document.createElement("div");
    card.className = "folder-card";
    // 整张文件夹用一个内联 SVG 绘制，严格按参考图的复合形状：
    // 背板 → 标签 → 封面窗口占位 → 封面图 → 前盖（曲线顶边）；
    // viewBox 0 0 100 77.23 + preserveAspectRatio=none 随卡片尺寸自适应（比例取自黄色参考图 1.27:1）
    card.innerHTML =
      '<div class="folder-cover">' +
        '<svg class="folder-svg" viewBox="0 0 100 77.23" preserveAspectRatio="none">' +
          '<path class="folder-back" d="M 3 10.71 L 94 10.71 Q 100 10.71 100 16.71 L 100 71.23 Q 100 77.23 94 77.23 L 6 77.23 Q 0 77.23 0 71.23 L 0 10.71 Z"/>' +
          '<path class="folder-tab" d="M 0 10.71 L 0.00 3.12 L 1.34 1.34 L 2.68 0.45 L 4.02 0.00 L 5.36 0.00 L 6.70 0.00 L 8.04 0.00 L 9.37 0.00 L 10.71 0.00 L 12.05 0.00 L 13.39 0.00 L 14.73 0.00 L 16.07 0.00 L 17.41 0.00 L 18.75 0.00 L 20.09 0.00 L 21.43 0.00 L 22.77 0.00 L 24.11 0.00 L 25.45 0.00 L 26.79 0.00 L 28.12 0.00 L 29.46 0.00 L 30.80 0.00 L 32.14 0.00 L 33.48 0.00 L 34.82 0.45 L 36.16 1.34 L 37.50 2.23 L 38.84 3.57 L 40.18 4.91 L 41.52 6.70 L 42.86 8.48 L 44.20 10.27 L 44.20 10.71 Z"/>' +
          '<rect class="folder-win" x="4.78" y="13.63" width="90.43" height="63.60" rx="1.5"/>' +
          '<image class="folder-img" x="4.78" y="13.63" width="90.43" height="63.60" href="" preserveAspectRatio="xMidYMid slice"/>' +
          '<g class="folder-vinyl">' +
            '<circle cx="50" cy="47" r="29" fill="url(#folderVinyl)"/>' +
            '<circle cx="50" cy="47" r="29" fill="url(#folderVinylRings)"/>' +
            '<g clip-path="url(#folderVinylClip)" filter="url(#folderVinylBlur)" fill="url(#folderVinylSheen)">' +
              '<path d="M 50 47 L 21.4 42.0 A 29 29 0 0 1 35.5 21.9 Z"/>' +
              '<path d="M 50 47 L 78.0 54.5 A 29 29 0 0 1 66.6 70.8 Z" opacity=".92"/>' +
              '<path d="M 50 47 L 57.5 19.0 A 29 29 0 0 1 67.9 24.1 Z" opacity=".62"/>' +
              '<path d="M 50 47 L 42.5 75.0 A 29 29 0 0 1 32.1 69.9 Z" opacity=".55"/>' +
              '<path d="M 50 47 L 75.1 32.5 A 29 29 0 0 1 78.6 42.0 Z" opacity=".40"/>' +
            '</g>' +
            '<circle cx="50" cy="47" r="28.2" fill="none" stroke="rgba(255,255,255,.08)" stroke-width=".7"/>' +
            '<circle cx="50" cy="47" r="22" fill="none" stroke="rgba(255,255,255,.05)" stroke-width=".6"/>' +
            '<circle cx="50" cy="47" r="16.5" fill="none" stroke="rgba(255,255,255,.04)" stroke-width=".6"/>' +
            '<circle class="folder-vinyl-label" cx="50" cy="47" r="9.6"/>' +
            '<circle cx="50" cy="47" r="1.5" fill="#0a0a0c"/>' +
          '</g>' +
          '<path class="folder-flap" d="M 4.00 48.30 L 7.19 48.30 L 10.38 48.30 L 13.57 48.30 L 16.76 48.30 L 19.95 48.30 L 23.14 48.15 L 26.33 47.72 L 29.52 47.08 L 32.71 46.29 L 35.90 45.39 L 39.09 44.46 L 42.28 43.54 L 45.47 42.71 L 48.66 42.01 L 51.84 41.51 L 55.03 41.26 L 58.22 41.25 L 61.41 41.25 L 64.60 41.25 L 67.79 41.25 L 70.98 41.25 L 74.17 41.25 L 77.36 41.25 L 80.55 41.25 L 83.74 41.25 L 86.93 41.25 L 90.12 41.25 L 93.31 41.25 L 96.50 41.25 Q 100 41.25 100 44.75 L 100 71.23 Q 100 77.23 94 77.23 L 6 77.23 Q 0 77.23 0 71.23 L 0 52.30 Q 0 48.30 4.00 48.30 Z"/>' +
          '<path class="folder-flap-edge" d="M 0 52.30 Q 0 48.30 4.00 48.30 L 7.19 48.30 L 10.38 48.30 L 13.57 48.30 L 16.76 48.30 L 19.95 48.30 L 23.14 48.15 L 26.33 47.72 L 29.52 47.08 L 32.71 46.29 L 35.90 45.39 L 39.09 44.46 L 42.28 43.54 L 45.47 42.71 L 48.66 42.01 L 51.84 41.51 L 55.03 41.26 L 58.22 41.25 L 61.41 41.25 L 64.60 41.25 L 67.79 41.25 L 70.98 41.25 L 74.17 41.25 L 77.36 41.25 L 80.55 41.25 L 83.74 41.25 L 86.93 41.25 L 90.12 41.25 L 93.31 41.25 L 96.50 41.25 Q 100 41.25 100 44.75" fill="none"/>' +
        '</svg>' +
      '</div>' +
      '<div class="folder-name" title="' + escapeHtml(item.path) + '">' + escapeHtml(item.name) + '</div>' +
      '<div class="folder-meta">' + escapeHtml(folderMeta(item.tracks)) + '</div>';
    grid.appendChild(card);
    card._tracks = item.tracks;
    // 封面：文件夹内图片优先（coverUrl 会先找同目录 folder.jpg 等），其次音频内嵌封面
    const imgEl = card.querySelector(".folder-img");
    const first = item.tracks[0] || null;
    if (imgEl && first && (first.path || first.archive)) {
      // 用 HTMLImage 探针检测加载成败，成功后再把地址写入 SVG <image> 的 href
      const probe = new Image();
      probe.onload = () => { if (imgEl.isConnected) imgEl.setAttribute("href", coverUrl(first)); };
      probe.onerror = () => { if (card.isConnected) card.classList.add("no-cover"); };
      probe.src = coverUrl(first);
    } else {
      card.classList.add("no-cover");
    }
    // 双击 → 生成/冲掉“文件夹播放”列表并切到播放列表面板
    card.addEventListener("dblclick", () => {
      ensureFolderPlaylist({ path: item.path, name: item.name }, card);
    });
    // 右键 → 打开文件夹菜单（添加到播放列表）
    card.addEventListener("contextmenu", (e) => {
      e.preventDefault(); e.stopPropagation();
      openFolderCtx(e, item);
    });
  });
}

// ===== 文件夹分页条 =====
// 上一页 / 下一页：翻到对应页并只重渲当前页（不需要重新扫描）。
// 枚举用 folders-grid 无法在面板隐藏时取得有效宽度，故统一在绑定处用面板可见判断，
// 并在窗口 resize 时重算列数、必要时重渲当前页。
function foldersPanelVisible() {
  const p = document.getElementById("panel-folders");
  return !!p && !p.classList.contains("hidden");
}
function bindFolderPager() {
  if (folderPagerBound) return;
  folderPagerBound = true;
  const prev = document.getElementById("pagerPrev");
  const next = document.getElementById("pagerNext");
  prev.addEventListener("click", () => {
    if (folderPage <= 0) return;
    folderPage--;
    renderFolderPage();
  });
  next.addEventListener("click", () => {
    const pages = Math.max(1, Math.ceil(folderItems.length / folderPerPage));
    if (folderPage >= pages - 1) return;
    folderPage++;
    renderFolderPage();
  });
  // 窗口缩放变化 → 每排数量变化 → 每页数量随之调整；仅当文件夹面板可见且尺寸稳定时重算
  let _lastW = 0;
  window.addEventListener("resize", () => {
    if (!foldersPanelVisible()) return;
    const w = document.getElementById("foldersGrid").clientWidth;
    if (w === _lastW) return;
    _lastW = w;
    setTimeout(() => { if (folderCalcLayout()) renderFolderPage(); }, 120);
  });
}
bindFolderPager();

// “文件夹播放”虚拟列表单例
const FOLDER_PL_ID = "folderplay";
function folderPlay() { return playlists.find(p => p.isFolder) || null; }

// 聚合某文件夹（考虑子项勾选）的全部曲目，按文件路径去重。
function folderSourceTracks(entry) {
  const seen = new Set();
  const order = [];
  (entry._tracks || []).forEach(t => {
    const idKey = t.id != null ? String(t.id) : (t.path || "");
    if (idKey && seen.has(idKey)) return;
    if (idKey) seen.add(idKey);
    order.push(t);
  });
  return order;
}

// 重建“文件夹播放”内容
function rebuildFolderList(entry) {
  const fpl = folderPlay();
  if (!fpl) return;
  const src = folderSourceTracks(entry);
  const removedId = (k) => (fpl.folderRemoved && fpl.folderRemoved.has(String(k)));
  const kept = [];
  const keptKeys = new Set();
  (fpl.folderOrder || []).forEach(k => {
    const t = src.find(x => String(x.id) === String(k) || String(x.path) === String(k));
    if (t) { kept.push(t); keptKeys.add(String(t.id)); }
  });
  const extras = src.filter(t => !keptKeys.has(String(t.id)));
  const merged = kept.concat(extras).filter(t => !removedId(t.id));
  fpl.tracks = merged;
  fpl.folderOrder = merged.map(t => String(t.id));
  if (plActive() && plActive().id === fpl.id) {
    if (current >= fpl.tracks.length) current = -1;
    if (selected >= fpl.tracks.length) selected = -1;
    selTracks.clear(); collapsedGroups.clear();
    tracks = fpl.tracks; viewTracks = fpl.tracks;
    renderQueue();
  }
}

// ===== 文件夹卡片右键菜单：添加到播放列表 =====
let fCtxTarget = null; // 右键目标文件夹条目（含 path/name/_tracks）
const fCtxMenuEl = () => document.getElementById("fCtxMenu");
const fCtxSubEl = () => document.getElementById("fCtxSub");

// 重建二级子菜单内容：列出全部可编辑播放列表（排除 readonly 的虚拟/聚合列表）
function rebuildFolderPlSub() {
  const sub = fCtxSubEl();
  if (!sub) return;
  sub.innerHTML = "";
  const editable = playlists.filter(p => !p.readonly);
  if (!editable.length) {
    const empty = document.createElement("div");
    empty.className = "fctx-pl";
    empty.textContent = t("fCtxNoLists");
    empty.style.color = "var(--muted)";
    sub.appendChild(empty);
  } else {
    editable.forEach(p => {
      const it = document.createElement("div");
      it.className = "fctx-pl";
      it.textContent = plDisplayName(p);
      it.title = p.name;
      it.addEventListener("click", () => { folderCtxAdd(fCtxTarget, p); });
      sub.appendChild(it);
    });
  }
  const nw = document.createElement("div");
  nw.className = "fctx-pl fctx-new";
  nw.textContent = t("fCtxNewList");
  nw.addEventListener("click", () => { folderCtxAdd(fCtxTarget, null); });
  sub.appendChild(nw);
}

// 二级子菜单 hover 开关：用延迟关闭消除“一级项→子菜单”间隙导致的消失抖动
let fCtxSubTimer = null;
let fCtxSubBound = false;
function openFSub() {
  if (fCtxSubTimer) { clearTimeout(fCtxSubTimer); fCtxSubTimer = null; }
  const s = fCtxSubEl();
  if (s) s.classList.remove("hidden");
}
function scheduleCloseFSub() {
  if (fCtxSubTimer) clearTimeout(fCtxSubTimer);
  fCtxSubTimer = setTimeout(() => closeFSub(), 220);
}
function closeFSub() {
  if (fCtxSubTimer) { clearTimeout(fCtxSubTimer); fCtxSubTimer = null; }
  const s = fCtxSubEl();
  if (s) s.classList.add("hidden");
}
function bindFSubHover() {
  if (fCtxSubBound) return;
  fCtxSubBound = true;
  const add = document.getElementById("fCtxAdd");
  const sub = fCtxSubEl();
  if (add) {
    add.addEventListener("mouseenter", openFSub);
    add.addEventListener("mouseleave", scheduleCloseFSub);
  }
  if (sub) {
    sub.addEventListener("mouseenter", openFSub);
    sub.addEventListener("mouseleave", closeFSub);
  }
}

// ===== 浮层互斥：打开任一 右键菜单/主菜单/音效/音量 时，先关闭其他所有 =====
function closeAllFloaters(exceptId) {
  if (exceptId !== "menuDropdown") toggleMenu(false);
  if (exceptId !== "fxPop") { const p = document.getElementById("fxPop"); if (p) p.classList.remove("open"); const fb = document.getElementById("btnFx"); if (fb) fb.classList.remove("active"); }
  if (exceptId !== "volPop") { const p = document.getElementById("volPop"); if (p) p.classList.remove("open"); const vb = document.getElementById("btnVol"); if (vb) vb.classList.remove("active"); }
  if (exceptId !== "ctxMenu") closeCtxMenu();
  if (exceptId !== "grpMenu") closeGrpMenu();
  if (exceptId !== "lyrMenu") closeLyrMenu();
  if (exceptId !== "plMenu") closePlMenu();
  if (exceptId !== "plMoreMenu") plMoreHide();
  if (exceptId !== "fCtxMenu") closeFolderCtx();
}

// 打开文件夹右键菜单
function openFolderCtx(e, item) {
  bindFSubHover();
  closeAllFloaters("fCtxMenu");
  fCtxTarget = item;
  rebuildFolderPlSub();
  const m = fCtxMenuEl();
  m.classList.remove("hidden");
  closeFSub(); // 子菜单默认收起，悬停“添加到播放列表”再展开
  const mw = m.offsetWidth, mh = m.offsetHeight;
  let x = e.clientX, y = e.clientY;
  if (x + mw > window.innerWidth - 8) x = window.innerWidth - mw - 220; // 预留右侧二级菜单空间
  if (y + mh > window.innerHeight - 8) y = window.innerHeight - mh - 8;
  m.style.left = x + "px";
  m.style.top = y + "px";
}
function closeFolderCtx() {
  if (fCtxSubTimer) { clearTimeout(fCtxSubTimer); fCtxSubTimer = null; }
  const s = fCtxSubEl();
  if (s) s.classList.add("hidden");
  const m = fCtxMenuEl();
  if (m) m.classList.add("hidden");
  fCtxTarget = null;
}
// 右键菜单「播放该文件夹」：等价于双击
document.getElementById("fCtxPlay").addEventListener("click", () => {
  const item = fCtxTarget;
  closeFolderCtx();
  if (!item) return;
  ensureFolderPlaylist({ path: item.path, name: item.name, _tracks: item.tracks || item._tracks || [] }, item);
});
// 右键菜单「移除该文件夹」：根文件夹 = 直接移除；子文件夹 = 取消勾选
document.getElementById("fCtxReveal").addEventListener("click", () => {
  const item = fCtxTarget;
  closeFolderCtx();
  if (!item || !item.tracks || !item.tracks.length) return;
  const p = item.tracks[0].path;
  if (p) Call.ByID(MID.reveal, p).catch(() => {});
});
document.getElementById("fCtxRemove").addEventListener("click", () => {
  const item = fCtxTarget;
  closeFolderCtx();
  if (!item) return;
  const rp = normPath(item.path);
  const ri = folders.findIndex(f => normPath(f.path) === rp);
  if (ri >= 0) {
    removeFolder(ri);
    notify && notify(t("fCtxRemovedRoot", { name: item.name }));
    return;
  }
  // 子文件夹：找到所属根目录并对其取消勾选。
  // 不要求子目录已在根.children 中（从未被勾选取舍过的子目录不在其中），
  // setFmChildEnabled 会在缺失时自动添加并置为禁用。
  let owner = null, bestLen = -1;
  folders.forEach(f => {
    const fp = normPath(f.path);
    if (rp !== fp && rp.startsWith(fp + "/") && fp.length > bestLen) {
      owner = f; bestLen = fp.length;
    }
  });
  if (owner) {
    setFmChildEnabled(owner, item.path, false);
    notify && notify(t("fCtxRemovedChild", { name: item.name }));
  } else {
    notify && notify(t("fCtxNotFound"));
  }
});

// 把某文件夹的全部歌曲追加到目标普通播放列表；target 为 null 时新建列表
function folderCtxAdd(entry, target) {
  closeFolderCtx();
  const tracksList = entry && (entry._tracks || entry.tracks);
  if (!tracksList || !tracksList.length) {
    notify && notify(t("fCtxEmpty"));
    return;
  }
  const isNew = !target;
  if (isNew) target = plNew(); // 新建列表并切换到它（plNew 内部 switchPlaylist）
  if (!target.tracks) target.tracks = [];
  const src = tracksList;
  const seen = new Set(target.tracks.map(x => x.id != null ? String(x.id) : (x.path || "")));
  const add = [];
  src.forEach(t => {
    const k = t.id != null ? String(t.id) : (t.path || "");
    if (k && seen.has(k)) return;
    if (k) seen.add(k);
    add.push(t);
  });
  // push 保持与全局 tracks（switchPlaylist 建立的对象引用）同步
  for (let i = 0; i < add.length; i++) target.tracks.push(add[i]);
  if (plActive() && plActive().id === target.id) {
    tracks = target.tracks; viewTracks = target.tracks;
    renderQueue();
  }
  persistTracks();
  notify && notify(isNew
    ? t("fCtxNewDone", { n: add.length })
    : t("fCtxAddedList", { name: plDisplayName(target), n: add.length }));
}

// 创建/复位“文件夹播放”列表并切换到它、切到播放列表面板
function ensureFolderPlaylist(entry, card) {
  if (!entry || !entry.path) return null;
  if (!card) card = { _tracks: entry._tracks || [] };
  if (card._tracks && Array.isArray(card._tracks)) entry._tracks = card._tracks;
  let fpl = folderPlay();
  if (!fpl) {
    fpl = { id: FOLDER_PL_ID, name: "文件夹播放", readonly: true, isFolder: true, virtual: true,
            folderPath: entry.path, folderName: entry.name || entry.path, folderTracks: entry._tracks || [],
            folderOrder: [], folderRemoved: new Set(), tracks: [] };
    const defIdx = playlists.findIndex(p => p.protected);
    const ins = defIdx >= 0 ? defIdx + 1 : playlists.length;
    playlists.splice(ins, 0, fpl);
  } else {
    fpl.folderPath = entry.path;
    fpl.folderName = entry.name || entry.path;
    fpl.folderTracks = entry._tracks || [];
    fpl.folderOrder = [];
    fpl.folderRemoved = new Set();
    fpl.tracks = [];
    fpl.isFolder = true;
  }
  rebuildFolderList(entry);
  switchPlaylist(fpl.id);
  document.querySelectorAll(".tab").forEach(x => x.classList.remove("active"));
  document.querySelectorAll(".panel").forEach(x => x.classList.add("hidden"));
  document.getElementById("panel-list").classList.remove("hidden");
  const listTab = document.querySelector('.tab[data-panel="list"]');
  if (listTab) listTab.classList.add("active");
  renderPlaylistTabs();
  return fpl;
}

// 标记“文件夹播放”中的曲目为“手动删除”（会话内隐藏，源文件夹不受影响）。
function markFolderRemoved(fpl, tracksToRemove) {
  if (!fpl) return;
  if (!(fpl.folderRemoved instanceof Set)) fpl.folderRemoved = new Set();
  tracksToRemove.forEach(t => { if (t && t.id != null) fpl.folderRemoved.add(String(t.id)); });
}

// ===== 文件夹管理面板 =====
function openFolderManage() {
  closeFolderSearch();
  document.getElementById("folderManagePanel").classList.remove("hidden");
  document.getElementById("btnFolderManage").classList.add("active");
  document.getElementById("btnFolderList").classList.remove("active");
  renderFolderManage();
}
function closeFolderManage() {
  closeFolderSearch();
  document.getElementById("folderManagePanel").classList.add("hidden");
  document.getElementById("btnFolderManage").classList.remove("active");
  document.getElementById("btnFolderList").classList.add("active");
}
// 文件夹管理面板：树形展示，默认全部收起，点小三角逐级展开子文件夹
const fmExpanded = new Set(); // 已展开的目录（归一化路径）
function renderFolderManage() {
  const list = document.getElementById("folderManageList");
  if (!list) return;
  list.innerHTML = "";
  if (!folders || !folders.length) {
    list.innerHTML = '<div class="fm-empty">' + t("folderEmpty") + '</div>';
    return;
  }
  const mkw = (folderFilter || "").trim().toLowerCase() || null;
  folders.forEach((f, idx) => {
    const row = document.createElement("div");
    row.className = "fm-folder";
    list.appendChild(row);
    // 扫描完成后构建层级；过滤模式下由树内递归决定展示哪些节点
    scanFolderDetail(f.path).then(res => {
      if (!row.isConnected) return;
      row.innerHTML = "";
      const tree = res.tree || { path: f.path, name: f.name || f.path, tracks: 0, children: [] };
      const nodeEl = fmNodeRow(tree, f, 0, idx, mkw);
      if (nodeEl) row.appendChild(nodeEl); else row.style.display = "none";
    });
  });
}

// 判断某目录节点或其子树中是否有名称/路径含关键词的节点（过滤用）
function kwHasMatch(node, kw) {
  if (!kw) return true;
  if (((node.name || "") + " " + (node.path || "")).toLowerCase().includes(kw)) return true;
  return (node.children || []).some(c => kwHasMatch(c, kw));
}

// 构建一个目录节点（行 + 子级容器）
function fmNodeRow(node, f, depth, rootIdx, kw) {
  // 过滤模式下：本节点及其子树均无匹配 → 整棵不渲染
  if (kw && !kwHasMatch(node, kw)) return null;
  const wrap = document.createElement("div");
  wrap.className = "fm-node";
  const isRoot = depth === 0;
  const head = document.createElement("div");
  head.className = "fm-head";
  if (depth > 0) head.style.paddingLeft = (depth * 12) + "px";

  const hasKids = !!(node.children && node.children.length);
  const tri = document.createElement("button");
  tri.className = "fm-tri";
  if (hasKids) {
    const fkey = normPath(node.path);
    const open = kw ? true : fmExpanded.has(fkey);
    tri.textContent = "▶"; // 统一字形，靠旋转表示展开/收起
    if (open) tri.classList.add("open");
    tri.title = open ? t("folderCollapse") : t("folderExpand");
    tri.addEventListener("click", (e) => {
      e.stopPropagation();
      const key = normPath(node.path);
      const willOpen = !fmExpanded.has(key);
      if (willOpen) fmExpanded.add(key); else fmExpanded.delete(key);
      tri.classList.toggle("open", willOpen);
      tri.title = willOpen ? t("folderCollapse") : t("folderExpand");
      syncFmKids(wrap, node, f, depth, rootIdx, kw);
    });
  } else {
    tri.classList.add("fm-tri-empty");
    tri.disabled = true;
  }
  head.appendChild(tri);

  const nameEl = document.createElement("span");
  nameEl.className = "fm-name";
  nameEl.textContent = node.name || f.name || f.path;
  nameEl.title = node.path;
  if (isRoot) {
    head.appendChild(nameEl);
  } else {
    // 子目录：复选框控制是否纳入卡片墙（默认勾选）
    const lab = document.createElement("label");
    lab.className = "fm-self";
    const cb = document.createElement("input");
    cb.type = "checkbox";
    cb.checked = fmChildEnabled(f, node.path);
    cb.addEventListener("change", () => setFmChildEnabled(f, node.path, cb.checked));
    lab.appendChild(cb);
    lab.appendChild(nameEl);
    head.appendChild(lab);
  }
  if (node.tracks > 0) {
    const cnt = document.createElement("span");
    cnt.className = "fm-count";
    cnt.textContent = String(node.tracks);
    head.appendChild(cnt);
  }

  if (isRoot) {
    const remove = document.createElement("button");
    remove.className = "fm-remove"; remove.textContent = "✕";
    remove.title = t("folderRemoveAll");
    remove.addEventListener("click", (e) => { e.stopPropagation(); removeFolder(rootIdx); });
    head.appendChild(remove);
  }
  wrap.appendChild(head);
  syncFmKids(wrap, node, f, depth, rootIdx, kw);
  return wrap;
}

// 按展开状态渲染/移除某节点的子级容器
function syncFmKids(wrap, node, f, depth, rootIdx, kw) {
  const old = wrap.querySelector(":scope > .fm-kids");
  if (old) old.remove();
  if (!node.children || !node.children.length) return;
  const key = normPath(node.path);
  // 过滤模式下强制展开以显示匹配子级（否则匹配的子节点看不到）；默认仅按展开状态渲染
  if (!kw && !fmExpanded.has(key)) return;
  let kids = node.children;
  if (kw) kids = kids.filter(ch => kwHasMatch(ch, kw));
  if (!kids.length) return;
  const box = document.createElement("div");
  box.className = "fm-kids";
  kids.forEach(ch => {
    const sub = fmNodeRow(ch, f, depth + 1, rootIdx, kw);
    if (sub) box.appendChild(sub);
  });
  if (box.children.length) wrap.appendChild(box);
}

// 子目录勾选状态：默认包含，只记录被显式取消的路径
function fmChildEnabled(f, path) {
  const key = normPath(path);
  const hit = (f.children || []).find(c => normPath(c.path) === key);
  return hit ? !!hit.enabled : true;
}
function setFmChildEnabled(f, path, enabled) {
  if (!Array.isArray(f.children)) f.children = [];
  const key = normPath(path);
  const hit = f.children.find(c => normPath(c.path) === key);
  if (hit) hit.enabled = enabled; else f.children.push({ path, enabled });
  // 勾选变化 → 该根目录缓存失效：清除内存缓存并从索引删除，下次渲染时重扫
  delete folderDetailCache[f.path];
  scheduleSaveFolderIndex();
  saveFolders();
  folderScheduleRender();
}
// 删除一个文件夹（并清掉相关临时列表与喜爱联动）
async function removeFolder(idx) {
  const f = folders[idx];
  if (!f) return;
  folders.splice(idx, 1);
  // 若当前“文件夹播放”正指向该文件夹（含其子文件夹），切回默认列表
  const fpl = folderPlay();
  const rp = normPath(f.path);
  const fp = normPath(fpl && fpl.folderPath);
  if (fpl && fp && (fp === rp || fp.startsWith(rp + "/"))) {
    // 关闭文件夹临时列表，回默认列表
    const defIdx = playlists.findIndex(p => p.protected);
    const def = playlists[defIdx] || playlists.find(p => p.id === "default") || playlists[0];
    playlists = playlists.filter(p => p.id !== FOLDER_PL_ID);
    if (activeListId === FOLDER_PL_ID && def) switchPlaylist(def.id);
    renderPlaylistTabs();
  }
  delete folderDetailCache[f.path];
  scheduleSaveFolderIndex(); // 同步删除索引中的该项
  await saveFolders();
  rebuildFavList(); // “我喜爱的”不再含该文件夹歌曲
  renderFolderManage();
  renderFolders();
}
// 重新扫描按钮：清空内存缓存并清空持久化索引，随后全量重扫并重建索引
async function reloadFolders() {
  folderDetailCache = {};
  try { await Call.ByID(MID.saveFolderIndex, {}); } catch (_) {}
  // 重新扫描前先存回当前集合（新子项已写入 f.children）
  renderFolders();
  const mp = document.getElementById("folderManagePanel");
  if (mp && !mp.classList.contains("hidden")) renderFolderManage();
}

// 延迟渲染：集合变化后统一重建卡片墙，避免频繁重绘
let _folderRenderT = null;
function folderScheduleRender() {
  if (_folderRenderT) return;
  _folderRenderT = setTimeout(() => { _folderRenderT = null; renderFolders(); }, 200);
}

// switchPlaylist：把当前激活列表的 tracks 提交回去，再切换到目标列表。
// 切换时停止播放、重置选中/索引，使“播放队列 = 当前列表顺序”。
function switchPlaylist(id, opts) {
  opts = opts || {};
  // 先提交当前列表（启动装载时全局 tracks 尚未指向目标列表，需跳过以免空数组覆盖）
  if (!opts.noCommit) commitTracks();
  // 记住当前列表的竖向滚动位置，切走后回来可恢复
  if (activeListId != null && queueEl) listScrollPos[activeListId] = queueEl.scrollTop;
  const target = playlists.find(p => p.id === id);
  if (!target) { ensurePlaylistDefault(); return; }
  activeListId = target.id;
  tracks = target.tracks;
  // 正在播放的曲目若在目标列表中，则按对象重定位 current（否则维持 -1）。
  // 这样切换标签不再丢失播放标记：实心箭头/封面定位/自动切歌都保留。
  const pt = playingTrack;
  const nc = (pt != null) ? tracks.indexOf(pt) : -1;
  current = nc;
  selected = nc >= 0 ? nc : -1;
  selTracks.clear();
  if (nc >= 0) selTracks.add(pt);
  collapsedGroups.clear();
  viewTracks = tracks;
  renderRef({ preserveScroll: false }); // 切换列表不回补旧列表滚动位置，避免回顶/跳中部
  renderPlaylistTabs();
}
function renderRef(opts) { renderQueue(opts || {}); }

// ===== 多列表标签栏 =====
let plTabsBound = false;
let plMoreBtn = null;          // 溢出“⋮”按钮（标签超出时显示）
let plRightBound = false;      // 右侧 ⋮/+ 按钮列是否已构建（只构建一次，位于滚动容器之外）
let plMoreOpen = false;        // 下拉菜单是否展开
let dragPlId = null;           // 拖动排序：当前被拖拽的列表 id
// 特殊/虚拟列表的显示名：按当前语言翻译，其余普通列表直接用用户自定义名
function plDisplayName(p) {
  if (!p) return "";
  if (p.isFav) return t("plFav");
  if (p.isAlbum) return t("plAlbums");
  if (p.isFolder) return t("plFolders");
  if (p.id === "default") return t("plDefault");
  return p.name;
}
function renderPlaylistTabs() {
  const bar = document.getElementById("plTabs");
  if (!bar) return;
  const stScroll = bar.scrollLeft; // 记住标签栏横向滚动位置，重绘后恢复（避免回顶）
  // 给标签栏绑定鼠标滚轮→横向滚动（只绑一次，bar 容器本身不变）
  if (!plTabsBound) {
    bar.addEventListener("wheel", (e) => {
      if (Math.abs(e.deltaX) > Math.abs(e.deltaY)) return; // 触控板横滑保留原生
      bar.scrollLeft += e.deltaY;
      e.preventDefault();
    }, { passive: false });
    window.addEventListener("resize", () => plOverflowCheck(bar));
    plTabsBound = true;
  }
  bar.innerHTML = "";
  playlists.forEach(p => {
    const tab = document.createElement("div");
    tab.className = "pl-tab" + (p.id === activeListId ? " active" : "") + (p.readonly ? " readonly" : "") + (p.protected ? " protected" : "") + (p.isFav ? " fav" : "") + (p.isAlbum ? " album" : "") + (p.isFolder ? " folder" : "");
    tab.dataset.id = p.id;
    if (p.readonly) {
      const ico = document.createElement("span");
      ico.className = "pl-tab-ico" + (p.isFav ? " fav" : "") + (p.isAlbum ? " album" : "") + (p.isFolder ? " folder" : "");
      ico.textContent = p.isFav ? "♥" : (p.isAlbum ? "♪" : (p.isFolder ? "▣" : "◉")); // 专辑播放用音符；文件夹播放用文件夹符号
      tab.appendChild(ico);
    }
    const name = document.createElement("span");
    name.className = "pl-tab-name";
    name.textContent = plDisplayName(p);
    tab.appendChild(name);
    // 删除按钮已去掉（易误删），统一通过右键菜单管理
    tab.addEventListener("click", () => { if (p.id !== activeListId) switchPlaylist(p.id); });
    tab.addEventListener("dblclick", () => { if (!p.readonly && !p.protected) plRename(p.id); });
    // stopPropagation：避免冒泡到 document 的 contextmenu 监听导致刚打开的菜单被立刻关闭
    tab.addEventListener("contextmenu", (e) => { e.preventDefault(); e.stopPropagation(); plCtxMenu(e, p); });
    // 拖动排序
    tab.draggable = !p.isFav && !p.isAlbum && !p.isFolder; // 虚拟/单例列表固定不参与标签拖动
    tab.addEventListener("dragstart", (e) => {
      dragPlId = p.id;
      e.dataTransfer.effectAllowed = "move";
      try { e.dataTransfer.setData("text/plain", p.id); } catch (_) {}
      tab.classList.add("dragging");
    });
    tab.addEventListener("dragend", () => {
      dragPlId = null;
      tab.classList.remove("dragging");
      bar.querySelectorAll(".pl-tab.drop-target").forEach(t => t.classList.remove("drop-target"));
    });
    tab.addEventListener("dragover", (e) => {
      if (!dragPlId || dragPlId === p.id) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = "move";
      bar.querySelectorAll(".pl-tab.drop-target").forEach(t => t.classList.remove("drop-target"));
      tab.classList.add("drop-target");
    });
    tab.addEventListener("dragleave", () => tab.classList.remove("drop-target"));
    tab.addEventListener("drop", (e) => {
      e.preventDefault(); e.stopPropagation();
      plReorderTabs(dragPlId, p.id);
    });
    bar.appendChild(tab);
  });
  // 右侧按钮列：作为 pl-bar 的独立兄弟（在滚动容器之外），只构建一次，不遮挡标签
  if (!plRightBound) {
    const rightHost = document.querySelector(".pl-right");
    if (rightHost) {
      plMoreBtn = document.createElement("button");
      plMoreBtn.className = "pl-more"; plMoreBtn.textContent = "⋮"; plMoreBtn.title = t("plAll");
      plMoreBtn.addEventListener("click", () => plMoreToggle());
      rightHost.appendChild(plMoreBtn);
      const add = document.createElement("button");
      add.className = "pl-add"; add.textContent = "+"; add.title = t("plNew");
      add.addEventListener("click", () => plNew());
      rightHost.appendChild(add);
      plRightBound = true;
    }
  }
  plMoreRebuild();
  plOverflowCheck(bar);
  // 恢复横向滚动位置：重建 DOM 会清零 scrollLeft，重绘后还原（同时 clamp 到有效范围）
  requestAnimationFrame(() => {
    const max = bar.scrollWidth - bar.clientWidth;
    bar.scrollLeft = Math.min(stScroll, Math.max(0, max));
  });
}

function plOverflowCheck(bar) {
  if (!bar) bar = document.getElementById("plTabs");
  if (!bar) return;
  // bar 为受 flex 约束的滚动容器，scrollWidth 是标签内容宽，clientWidth 是可视宽
  const overflow = bar.scrollWidth > bar.clientWidth + 1; // +1 容忍亚像素误差
  bar.classList.toggle("pl-tabs-overflow", overflow);
  if (plMoreBtn) {
    plMoreBtn.style.display = overflow ? "inline-flex" : "none"; // 按钮在容器之外，显式控制显隐
    if (!overflow) plMoreHide();
  }
}

// 重建“⋮”下拉菜单：列出全部播放列表（激活项高亮），点击切换到对应列表
function plMoreRebuild() {
  const m = document.getElementById("plMoreMenu");
  if (!m) return;
  m.innerHTML = "";
  playlists.forEach(p => {
    const it = document.createElement("div");
    it.className = "pl-more-item" + (p.id === activeListId ? " active" : "");
    it.innerHTML = '<span class="m-dot">' + (p.id === activeListId ? "●" : "") + '</span><span class="m-name"></span>';
    it.querySelector(".m-name").textContent = p.name;
    it.addEventListener("click", () => {
      plMoreHide();
      if (p.id !== activeListId) { switchPlaylist(p.id); plRevealTab(p.id); }
    });
    m.appendChild(it);
  });
}

// 把指定 id 的标签滚动到标签栏可视区域（用于从⋮下拉选择后定位）
function plRevealTab(id) {
  // 双层 rAF：必须晚于 renderPlaylistTabs 里“恢复横向滚动位置”的那层 rAF 执行，
  // 否则刚设置的新 scrollLeft 会被恢复逻辑覆盖（从⋮下拉选择被隐藏列表时定位失效）。
  // 用 scrollIntoView(inline:'nearest') 由引擎计算最贴近的可视位移，比手算 scrollLeft 更可靠。
  requestAnimationFrame(() => {
    requestAnimationFrame(() => {
      const tab = document.querySelector('.pl-tab[data-id="' + id + '"]');
      if (tab) tab.scrollIntoView({ block: "nearest", inline: "nearest", behavior: "smooth" });
    });
  });
}

// 拖动排序：把 fromId 列表移动到 toId 位置（前），默认列表保持固定在首位
function plReorderTabs(fromId, toId) {
  if (!fromId || fromId === toId) return;
  const from = playlists.findIndex(x => x.id === fromId);
  const to = playlists.findIndex(x => x.id === toId);
  if (from < 0 || to < 0) return;
  const [moved] = playlists.splice(from, 1);
  playlists.splice(to, 0, moved); // 删除 from 后 to 已左移，直接插到 to 即可
  ensureFavList();      // “我喜爱的”始终钉在最左
  normalizeDefaultList(); // 默认列表固定在喜爱列表右侧
  renderPlaylistTabs();
  plRevealTab(fromId);
  persistTracks();
}

// 在“⋮”按钮处定位并显示下拉菜单
function plMoreShow() {
  closeAllFloaters("plMoreMenu");
  const m = document.getElementById("plMoreMenu");
  if (!m || !plMoreBtn) return;
  plMoreRebuild();
  // 先显示（但不可见）以取得真实宽高，避免 display:none 时 offsetWidth=0 导致定位靠右越界
  m.classList.remove("hidden");
  m.style.visibility = "hidden";
  const mw = m.offsetWidth, mh = m.offsetHeight;
  const r = plMoreBtn.getBoundingClientRect();
  // 系统菜单弹层用全局屏幕/视口坐标定位，不随内容缩放而偏移；但本页是 body 用 CSS zoom
  // 实现的界面缩放档位：fixed 菜单的 left/top 和自身宽/高都会随 body zoom 再缩放(z倍)，
  // 而 getBoundingClientRect 返回的已是含 zoom 的视觉坐标。因此把“视觉位置”换算成
  // “配置坐标”时，仅位置除以 z；菜单宽高(被缩放)在取右/下边界时务必保持布局值不除 z，
  // 否则缩小档位下菜单右缘会偏左 mw*(1-z)，看起来偏左很多。
  const z = parseFloat(getComputedStyle(document.body).zoom) || 1;
  const gap = 6;
  // 横向：右缘精确对齐按钮右缘(视觉) => 配置 left = r.right/z - mw
  let L = r.right / z - mw;
  L = Math.max(gap / z, L);                                   // 左边界：渲染 left >= gap
  L = Math.min((window.innerWidth - gap) / z - mw, L);        // 右边界：渲染 right <= 视口-gap
  m.style.left = Math.round(L) + "px";
  // 纵向：优先下拉(顶缘对齐按钮底缘+4)，底部放不下则向上翻转
  const mhVis = mh * z;
  let T;
  if (r.bottom + 4 + mhVis <= window.innerHeight - gap) {
    T = (r.bottom + 4) / z;
  } else {
    T = (r.top - 4) / z - mh;                                 // 向上：渲染 top = r.top-4
  }
  T = Math.max(gap / z, T);
  m.style.top = Math.round(T) + "px";
  m.style.visibility = "";
  plMoreOpen = true;
}
function plMoreHide() {
  const m = document.getElementById("plMoreMenu");
  if (m) m.classList.add("hidden");
  plMoreOpen = false;
}
function plMoreToggle() {
  if (plMoreOpen) plMoreHide(); else plMoreShow();
}
// 点击下拉菜单以外的区域时关闭
document.addEventListener("click", (e) => {
  if (!plMoreOpen) return;
  const m = document.getElementById("plMoreMenu");
  if (m && (m.contains(e.target) || e.target === plMoreBtn)) return;
  plMoreHide();
});

// 标签重命名：内联输入框
function plRename(id) {
  const p = playlists.find(x => x.id === id);
  if (!p || p.readonly || p.protected) return;
  const tab = document.querySelector('.pl-tab[data-id="' + id + '"] .pl-tab-name');
  if (!tab) return;
  bubbleRename(tab, (val) => { p.name = val.trim() || p.name; renderPlaylistTabs(); persistTracks(); });
}
// 通用的内联改名（用于标签名节点）
function bubbleRename(el, onDone) {
  const old = el.textContent;
  const inp = document.createElement("input");
  inp.className = "pl-rename-input"; inp.value = old;
  el.replaceWith(inp);
  inp.focus(); inp.select();
  let done = false;
  const finish = (ok) => { if (done) return; done = true; if (ok && inp.value.trim()) onDone(inp.value.trim()); else renderPlaylistTabs(); };
  inp.addEventListener("blur", () => finish(false));
  inp.addEventListener("keydown", (e) => { e.stopPropagation(); if (e.key === "Enter") finish(true); else if (e.key === "Escape") finish(false); });
}

// 删除列表
function plDelete(id) {
  const idx = playlists.findIndex(p => p.id === id);
  if (idx < 0) return;
  const p = playlists[idx];
  if (p.readonly) return; // 只读列表不可删除
  if (p.protected) return; // 默认列表禁止删除
  if (playlists.length <= 1) { clearList(); return; } // 仅剩一个时清空它
  if (p.id === activeListId) {
    // 删除激活标签时回到它左侧的标签（idx-1，至少为 0；默认列表不会被删，故必然存在）
    const prevId = playlists[Math.max(0, idx - 1)].id;
    activeListId = null;
    playlists.splice(idx, 1);
    // 当前全局 tracks 属于“被删除的那个列表”，绝不能提交给切换后的列表，
    // 否则会用它（通常为空）覆盖目标列表的曲目。故 noCommit。
    switchPlaylist(prevId, { noCommit: true });
  } else {
    playlists.splice(idx, 1);
    renderPlaylistTabs();
  }
  persistTracks();
}

// 标签右键菜单：重命名 / 清空 / 复制 / 删除（使用固定 plMenu 元素，样式与列表右键菜单一致）
let plTarget = null; // 当前右键菜单指向的播放列表对象
function plCtxMenu(e, p) {
  plTarget = p;
  const m = document.getElementById("plMenu");
  document.getElementById("plMenuRename").style.display = (p.readonly || p.protected) ? "none" : "";
  document.getElementById("plMenuClear").style.display = p.readonly ? "none" : "";
  document.getElementById("plMenuDup").style.display = p.readonly ? "none" : "";
  document.getElementById("plMenuDelete").style.display = (p.readonly || p.protected || playlists.length <= 1) ? "none" : "";
  // 只读/受保护的列表（如“我喜爱的”）菜单项全部不可见：不弹出空菜单
  const any = [document.getElementById("plMenuRename"), document.getElementById("plMenuClear"),
    document.getElementById("plMenuDup"), document.getElementById("plMenuDelete")]
    .some(el => el.style.display !== "none");
  if (!any) { plTarget = null; return; }
  closeAllFloaters("plMenu");
  m.classList.remove("hidden");
  const mw = m.offsetWidth, mh = m.offsetHeight;
  let x = e.clientX, y = e.clientY;
  if (x + mw > window.innerWidth - 8) x = window.innerWidth - mw - 8;
  if (y + mh > window.innerHeight - 8) y = window.innerHeight - mh - 8;
  m.style.left = x + "px";
  m.style.top = y + "px";
}
function closePlMenu() { const m = document.getElementById("plMenu"); if (m) m.classList.add("hidden"); plTarget = null; }
document.getElementById("plMenuRename").addEventListener("click", () => { if (plTarget) plRename(plTarget.id); closePlMenu(); });
document.getElementById("plMenuClear").addEventListener("click", () => { if (plTarget) plClear(plTarget.id); closePlMenu(); });
document.getElementById("plMenuDup").addEventListener("click", () => { if (plTarget) plDuplicate(plTarget.id); closePlMenu(); });
document.getElementById("plMenuDelete").addEventListener("click", () => { if (plTarget) plDelete(plTarget.id); closePlMenu(); });
function plClear(id) {
  const p = playlists.find(x => x.id === id);
  if (!p || p.readonly) return;
  const wasActive = p.id === activeListId;
  p.tracks = [];
  if (wasActive) { tracks = p.tracks; current = -1; selected = -1; selTracks.clear(); collapsedGroups.clear(); viewTracks = tracks; renderQueue(); }
  renderPlaylistTabs();
  persistTracks();
}
function plDuplicate(id) {
  const p = playlists.find(x => x.id === id);
  if (!p || p.readonly) return;
  const copy = { id: plGenId(), name: p.name + " 副本", readonly: false, tracks: p.tracks.slice() };
  playlists.push(copy);
  switchPlaylist(copy.id);
  renderPlaylistTabs();
  persistTracks();
}

// ===== 菜单：打开文件 / 打开文件夹 / 清空 =====
async function pickAndOpenFiles() {
  const files = await Dialogs.OpenFile({
    CanChooseFiles: true,
    CanChooseDirectories: false,
    AllowsMultipleSelection: true,
    Title: "选择音频文件",
  });
  if (files && files.length) doAddPaths(files);
}
async function pickAndOpenFolder() {
  const dir = await Dialogs.OpenFile({
    CanChooseFiles: false,
    CanChooseDirectories: true,
    Title: "选择音频文件夹",
  });
  if (dir) doAddPaths([dir]);
}
function clearList() {
  const a = plActive();
  if (a && a.readonly) {
    // “我喜爱的”“专辑播放”为聚合只读列表，内容由其它列表自动汇总，不能直接清空
    notify(t('readonlyNoClear'));
    return;
  }
  tracks = [];
  commitTracks();
  current = -1;
  selected = -1;
  selTracks.clear();
  collapsedGroups.clear();
  if (cdMode) { Call.ByID(MID.cdStop); cdStopPoller(); cdMode = false; }
  Call.ByID(MID.stop);
  playing = false;
  renderQueue();
  persistTracks();
  npMetaEl.classList.add("np-empty");
  document.getElementById("npTitle").textContent = "—";
  document.getElementById("npArtist").textContent = "—";
  document.getElementById("npAlbum").textContent = "—";
  document.getElementById("npFormatInfo").textContent = "";
  document.getElementById("tbTitle").textContent = translate("tbTitle");
  document.getElementById("tbArtist").textContent = "";
  document.getElementById("curTime").textContent = "0:00";
  document.getElementById("totTime").textContent = "0:00";
  document.getElementById("seek").value = 0;
  setSeekFill(0, 1);
  document.getElementById("lyrics").innerHTML = '<div class="lyric-empty">' + translate("noLyrics") + '</div>';
  document.getElementById("lyricsMeta").textContent = translate("noLyrics");
  lyrics = [];
}

// ===== 汉堡菜单（三条横线）下拉：打开文件 / 打开文件夹 / 清空 / 设置 =====
function toggleMenu(open) {
  const d = document.getElementById("menuDropdown");
  const b = document.getElementById("btnMenu");
  const show = open === undefined ? !d.classList.contains("open") : open;
  if (show) closeAllFloaters("menuDropdown");
  d.classList.toggle("open", show);
  b.classList.toggle("open", show);
}
document.getElementById("btnMenu").addEventListener("click", (e) => {
  e.stopPropagation();
  toggleMenu();
});
document.getElementById("miOpenFiles").addEventListener("click", () => { toggleMenu(false); pickAndOpenFiles(); });
document.getElementById("miOpenFolder").addEventListener("click", () => { toggleMenu(false); pickAndOpenFolder(); });
document.getElementById("miOpenCD").addEventListener("click", () => { toggleMenu(false); openCD(); });
document.getElementById("miClear").addEventListener("click", () => { toggleMenu(false); clearList(); });
document.getElementById("miSettings").addEventListener("click", () => { toggleMenu(false); openSettings(); });
document.addEventListener("click", (e) => {
  if (!document.getElementById("menuDropdown").contains(e.target)) toggleMenu(false);
});
document.getElementById("miAbout").addEventListener("click", () => { toggleMenu(false); openAbout(); });

// ===== 歌曲列表右键菜单 =====
ctxMenuEl = document.getElementById("ctxMenu");
ctxRemoveBtn = document.getElementById("ctxRemove");
ctxRevealBtn = document.getElementById("ctxReveal");
ctxPropsBtn = document.getElementById("ctxProps");
ctxPlayNextBtn = document.getElementById("ctxPlayNext");
ctxSetPlayingBtn = document.getElementById("ctxSetPlaying");

function openCtxMenu(e, idx) {
  ctxTarget = idx;
  closeAllFloaters("ctxMenu");
  // “我喜爱的”为聚合列表，右键不提供“从列表中移除”；“专辑播放”可手动删除，保留该菜单
  const onFav = !!(plActive() && plActive().isFav);
  ctxRemoveBtn.style.display = onFav ? "none" : "";
  ctxMenuEl.classList.remove("hidden");
  const mw = ctxMenuEl.offsetWidth, mh = ctxMenuEl.offsetHeight;
  let x = e.clientX, y = e.clientY;
  if (x + mw > window.innerWidth - 8) x = window.innerWidth - mw - 8;
  if (y + mh > window.innerHeight - 8) y = window.innerHeight - mh - 8;
  ctxMenuEl.style.left = x + "px";
  ctxMenuEl.style.top = y + "px";

}
function closeCtxMenu() { if (ctxMenuEl) ctxMenuEl.classList.add("hidden"); ctxTarget = -1; }

// ===== 分组右键菜单（整组移除） =====
let grpTarget = -1; // 目标分组的首曲 tracks 索引
const grpMenuEl = document.getElementById("grpMenu");
const grpRemoveBtn = document.getElementById("grpRemove");
function openGrpMenu(e) {
  closeAllFloaters("grpMenu");
  // “我喜爱的”为聚合列表，右键不提供“整组从列表中移除”
  const onFav = !!(plActive() && plActive().isFav);
  grpRemoveBtn.style.display = onFav ? "none" : "";
  grpSortBtn.style.display = onFav ? "none" : "";
  // 唯一的“整组移除”项被隐藏（聚合只读列表）：不弹出空菜单
  if (grpRemoveBtn.style.display === "none") return;
  grpMenuEl.classList.remove("hidden");
  const mw = grpMenuEl.offsetWidth, mh = grpMenuEl.offsetHeight;
  let x = e.clientX, y = e.clientY;
  if (x + mw > window.innerWidth - 8) x = window.innerWidth - mw - 8;
  if (y + mh > window.innerHeight - 8) y = window.innerHeight - mh - 8;
  grpMenuEl.style.left = x + "px";
  grpMenuEl.style.top = y + "px";
}
function closeGrpMenu() { if (grpMenuEl) grpMenuEl.classList.add("hidden"); }
function removeGroup() {
  const start = grpTarget;
  closeGrpMenu();
  if (start < 0 || start >= tracks.length) return;
  const g = groupStartEnd(start), a = g.a, b = g.b, len = b - a;
  const removedCurrent = (current >= a && current < b);
  const removedSelected = (selected >= a && selected < b);
  // “专辑播放 / 文件夹播放”：手动删除仅隐藏于本会话列表，源列表不受影响
  const activeAlb = plActive() && plActive().isAlbum ? albumPlay() : null;
  if (activeAlb) markAlbumRemoved(activeAlb, tracks.slice(a, b));
  const activeFpl = plActive() && plActive().isFolder ? folderPlay() : null;
  if (activeFpl) markFolderRemoved(activeFpl, tracks.slice(a, b));
  tracks.splice(a, len);
  if (removedCurrent) {
    // 移除的是正在播放的分组 → 停止播放并复位显示
    if (cdMode) { Call.ByID(MID.cdStop); cdStopPoller(); cdMode = false; } else Call.ByID(MID.stop);
    current = -1; selected = -1;
    playing = false;
    npMetaEl.classList.add("np-empty");
    document.getElementById("npTitle").textContent = "—";
    document.getElementById("npArtist").textContent = "—";
    document.getElementById("npAlbum").textContent = "—";
    document.getElementById("tbTitle").textContent = translate("tbTitle");
    document.getElementById("tbArtist").textContent = "";
    document.getElementById("curTime").textContent = "0:00";
    document.getElementById("totTime").textContent = "0:00";
    document.getElementById("seek").value = 0; setSeekFill(0, 1);
    loadCover(null);
  } else {
    if (current > b - 1) current -= len;
    if (removedSelected) selected = -1;
    else if (selected > b - 1) selected -= len;
  }
  // 同步多选集合：剔除已移除的曲目，保留仍存在的选中项
  [...selTracks].forEach(t => { if (!tracks.includes(t)) selTracks.delete(t); });
  renderQueue();
  persistTracks();
  notify(t('grpRemoved',{n:len}));
}
grpRemoveBtn.addEventListener("click", removeGroup);

// ===== 分组右键：按音轨排序（只重排当前专辑分组区间 [a,b)，不影响列表其它歌） =====
const grpSortBtn = document.getElementById("grpSortTrack");
function sortGroupByTrack() {
  const start = grpTarget;
  closeGrpMenu();
  if (start < 0 || start >= tracks.length) return;
  const g = groupStartEnd(start), a = g.a, b = g.b, len = b - a;
  if (len < 2) return;
  const seg = tracks.slice(a, b);
  // 用对象引用在重排后稳健恢复播放/选中标记
  const curTrack = current >= 0 ? tracks[current] : null;
  const selTrack = selected >= 0 ? tracks[selected] : null;
  // 稳定排序：音轨号有效(>0)优先，音轨号未知(=0)排到组内末尾，其余按音轨号升序
  seg.sort((x, y) => {
    const xn = (x.trackNo || 0) > 0 ? 1 : 0;
    const yn = (y.trackNo || 0) > 0 ? 1 : 0;
    if (xn !== yn) return yn - xn;
    return (x.trackNo || 0) - (y.trackNo || 0);
  });
  // 仅重排该分组区间，其它曲目索引不受影响
  tracks.splice(a, len, ...seg);
  current = curTrack ? tracks.indexOf(curTrack) : -1;
  selected = selTrack ? tracks.indexOf(selTrack) : -1;
  const st = queueEl.scrollTop; // 保留滚动位置，避免排序后跳顶
  renderQueue();
  requestAnimationFrame(() => { queueEl.scrollTop = st; });
  persistTracks();
}
grpSortBtn.addEventListener("click", sortGroupByTrack);

// ===== 歌词右键菜单 =====
const lyrMenuEl = document.getElementById("lyrMenu");
const lyrRefreshBtn = document.getElementById("lyrRefresh");
const lyrCopyBtn = document.getElementById("lyrCopy");
const lyrSaveBtn = document.getElementById("lyrSave");
const lyricsPanel = document.getElementById("panel-lyrics");

function openLyrMenu(e) {
  // 无歌词时仍允许打开菜单（保留“重新获取歌词”），仅隐藏依赖歌词的复制/保存项
  const hasLyrics = lyrics.length > 0;
  if (lyrCopyBtn) lyrCopyBtn.style.display = hasLyrics ? "" : "none";
  if (lyrSaveBtn) lyrSaveBtn.style.display = hasLyrics ? "" : "none";
  closeGrpMenu(); closeCtxMenu();
  lyrMenuEl.classList.remove("hidden");
  const mw = lyrMenuEl.offsetWidth, mh = lyrMenuEl.offsetHeight;
  let x = e.clientX, y = e.clientY;
  if (x + mw > window.innerWidth - 8) x = window.innerWidth - mw - 8;
  if (y + mh > window.innerHeight - 8) y = window.innerHeight - mh - 8;
  lyrMenuEl.style.left = x + "px";
  lyrMenuEl.style.top = y + "px";
}
function closeLyrMenu() { if (lyrMenuEl) lyrMenuEl.classList.add("hidden"); }

lyricsPanel.addEventListener("contextmenu", (e) => {
  e.preventDefault();
  e.stopPropagation(); // 阻止全局 handler 关闭我们刚打开的歌词菜单
  closeCtxMenu();
  openLyrMenu(e);
});

// 复制整页歌词文本到剪贴板
function copyLyricsToClipboard() {
  const text = lyrics.map(l => l.text).join("\n");
  if (!text) return false;
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(text).then(
      () => OK(),
      () => { if (!fallbackCopy(text)) OK(); }
    );
  } else if (!fallbackCopy(text)) {
    return false;
  }
  return true;
}
function fallbackCopy(text) {
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.style.position = "fixed";
  ta.style.opacity = "0";
  document.body.appendChild(ta);
  ta.select();
  let ok = false;
  try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
  document.body.removeChild(ta);
  return ok;
}
// 轻量提示气泡：显示 2 秒后自动渐隐消失（替代浏览器原生 alert 大框）
let toastTimer = null;
function notify(msg) {
  const el = document.getElementById("toast");
  if (!el) return;
  el.textContent = String(msg).replace(/\s*\n\s*/g, " ");
  el.classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.remove("show"), 2000);
}
function OK() {
  notify(t('lyrCopied'));
}
// 加载气泡：压缩包/整轨音轨在物化（解压到临时文件）期间，仿导出 MP3 的 toast 气泡提示；
// 小气泡 + 转圈，不遮挡 UI、不阻塞操作（pointer-events:none）。
let loadingToastEl = null;
function ensureLoadingToast() {
  if (loadingToastEl) return loadingToastEl;
  const el = document.createElement("div");
  el.className = "load-toast";
  el.id = "loadToast";
  const spinner = document.createElement("div");
  spinner.className = "load-toast-spin";
  const txt = document.createElement("span");
  txt.className = "load-toast-text";
  el.appendChild(spinner);
  el.appendChild(txt);
  document.body.appendChild(el);
  loadingToastEl = el;
  return el;
}
// 显示加载气泡；text 可选（默认 i18n 的 loading 文案）。返回后先强制回流再等一帧，确保气泡真的画出来。
function showLoading(text) {
  const el = ensureLoadingToast();
  const txt = el.querySelector(".load-toast-text");
  txt.textContent = text || ((typeof t === "function") ? t("loading") : "正在加载…");
  el.classList.add("show");
  void el.getBoundingClientRect();
  requestAnimationFrame(() => requestAnimationFrame(() => {}));
}
function hideLoading() {
  const el = loadingToastEl || document.getElementById("loadToast");
  if (el) el.classList.remove("show");
}

lyrCopyBtn.addEventListener("click", () => {
  closeLyrMenu();
  if (!copyLyricsToClipboard()) notify(t('copyFail'));
});

lyrSaveBtn.addEventListener("click", async () => {
  const { artist = "", title = "" } = lyricTrack || {};
  closeLyrMenu();
  const res = await Call.ByID(MID.saveLyrics, artist || "", title || "", lyrics);
  // res 为绝对路径字符串（成功）或错误消息（以“失败”等中文提示开头）
  if (res && typeof res === "string" && !/失败|没有|无法/.test(res)) {
    notify(translate("lyrSaved"));
    // 已写入本地库，重新加载以便来源标签更新为“本地歌词库”
    const t = lyricTrack;
    if (t) loadLyricsFor(t);
  } else {
    notify(res || translate("saveFail"));
  }
});

// “重新获取歌词”：强制从在线来源换源重取（跳过当前来源，轮换到下一个）。
lyrRefreshBtn.addEventListener("click", async () => {
  const t = lyricTrack;
  if (!t) { closeLyrMenu(); return; }
  closeLyrMenu();
  const { artist = "", title = "" } = t;
  // 依据当前来源决定跳过的源，实现 QQ → 酷狗 → 歌词千寻 → 网易云 → LRCLIB → QQ 轮换
  // （后端 fetchOnline 会跳过 skipFrom 指向的源，从其下一个开始；lrclib 为末源，留空即从 QQ 绕回）
  const skipFrom =
    lyricsSource === "qq" ? "qq" :
    lyricsSource === "kugou" ? "kugou" :
    lyricsSource === "ease" ? "netease" :
    ""; // 无来源（本地/未命中）或 LRCLIB → 从 QQ 开始
  const meta = document.getElementById("lyricsMeta");
  const box = document.getElementById("lyrics");
  showLoading(translate("lyrLoading") || "正在重新获取歌词…");
  try {
    const res = await Call.ByID(MID.lrForce, artist || "", title || "", skipFrom);
    hideLoading();
    lyrics = res.lines || [];
    lyricsSource = res.source || "none";
    if (lyrics.length === 0) {
      box.innerHTML = '<div class="lyric-empty">' + translate("noLyrics") + '</div>';
      meta.textContent = translate("lyrNotFound", { t: t.title || "" });
      return;
    }
    box.innerHTML = "";
    lyrics.forEach((l, idx) => {
      const d = document.createElement("div");
      d.className = "lyric-line";
      d.textContent = l.text;
      d.dataset.i = idx;
      box.appendChild(d);
    });
    const srcLabel =
      lyricsSource === "ease" ? translate("lyrSrcEase") :
      lyricsSource === "qq" ? translate("lyrSrcQQ") :
      lyricsSource === "kugou" ? translate("lyrSrcKugou") :
      lyricsSource === "lrclib" ? translate("lyrSrcLrclib") : "";
    meta.textContent = srcLabel + " — " + (t.title || "") + " / " + (t.artist || "");
    lyricFollow = !!playing;
    lastLyricIdx = -1;
    updateLyrics(Number(document.getElementById("seek").value) * 1000 || 0);
    if (lyrBox.clientHeight > 0) alignLyricsToCurrent(false);
    checkWeather();
    notify(translate("lyrRefreshed") || "歌词已更新");
  } catch (e) {
    hideLoading();
    box.innerHTML = '<div class="lyric-empty">' + translate("lyrFetchFail") + '</div>';
  }
});

function removeTrack() {
  const i = ctxTarget;
  closeCtxMenu();
  if (i < 0 || i >= tracks.length) return;
  // 右键目标在多选集合内 → 批量移除整个集合
  if (selTracks.size > 1 && selTracks.has(tracks[i])) { removeTracks([...selTracks]); return; }
  // “专辑播放 / 文件夹播放”：手动删除仅隐藏于本会话列表，源列表不受影响
  const activeAlb = plActive() && plActive().isAlbum ? albumPlay() : null;
  if (activeAlb) markAlbumRemoved(activeAlb, [tracks[i]]);
  const activeFpl = plActive() && plActive().isFolder ? folderPlay() : null;
  if (activeFpl) markFolderRemoved(activeFpl, [tracks[i]]);
  const removedCurrent = (i === current);
  tracks.splice(i, 1);
  if (removedCurrent) {
    // 移除的是正在播放的曲目 → 停止播放并复位显示
    if (cdMode) { Call.ByID(MID.cdStop); cdStopPoller(); cdMode = false; } else Call.ByID(MID.stop);
    current = -1; selected = -1;
    playing = false;
    npMetaEl.classList.add("np-empty");
    document.getElementById("npTitle").textContent = "—";
    document.getElementById("npArtist").textContent = "—";
    document.getElementById("npAlbum").textContent = "—";
    document.getElementById("tbTitle").textContent = translate("tbTitle");
    document.getElementById("tbArtist").textContent = "";
    document.getElementById("curTime").textContent = "0:00";
    document.getElementById("totTime").textContent = "0:00";
    document.getElementById("seek").value = 0; setSeekFill(0, 1);
    loadCover(null);
  } else {
    if (i < current) current--;
    if (i === selected) selected = (i > 0 ? i - 1 : -1);
    else if (i < selected) selected--;
  }
  // 同步多选集合为修正后的单选
  selTracks.clear();
  if (selected >= 0 && tracks[selected]) selTracks.add(tracks[selected]);
  renderQueue();
  persistTracks();
}

// 批量移除（多选 + Del 键）：按对象引用过滤；正在播放曲被移除则停止并复位
function removeTracks(list) {
  const rm = new Set(list.filter(t => tracks.includes(t)));
  if (!rm.size) return;
  // “专辑播放 / 文件夹播放”：手动删除仅隐藏于本会话列表，源列表不受影响
  const activeAlb = plActive() && plActive().isAlbum ? albumPlay() : null;
  if (activeAlb) markAlbumRemoved(activeAlb, [...rm]);
  const activeFpl = plActive() && plActive().isFolder ? folderPlay() : null;
  if (activeFpl) markFolderRemoved(activeFpl, [...rm]);
  const removedCurrent = current >= 0 && rm.has(tracks[current]);
  const curTrack = (!removedCurrent && current >= 0) ? tracks[current] : null;
  tracks = tracks.filter(t => !rm.has(t));
  commitTracks();
  selTracks.clear();
  if (removedCurrent) {
    if (cdMode) { Call.ByID(MID.cdStop); cdStopPoller(); cdMode = false; } else Call.ByID(MID.stop);
    current = -1; selected = -1;
    playing = false;
    npMetaEl.classList.add("np-empty");
    document.getElementById("npTitle").textContent = "—";
    document.getElementById("npArtist").textContent = "—";
    document.getElementById("npAlbum").textContent = "—";
    document.getElementById("tbTitle").textContent = translate("tbTitle");
    document.getElementById("tbArtist").textContent = "";
    document.getElementById("curTime").textContent = "0:00";
    document.getElementById("totTime").textContent = "0:00";
    document.getElementById("seek").value = 0; setSeekFill(0, 1);
    loadCover(null);
  } else {
    current = curTrack ? tracks.indexOf(curTrack) : -1;
    selected = -1;
  }
  renderQueue();
  persistTracks();
  notify(t('removedN',{n:rm.size}));
}

ctxRemoveBtn.addEventListener("click", removeTrack);
ctxRevealBtn.addEventListener("click", revealInExplorer);

function revealInExplorer() {
  const i = ctxTarget;
  closeCtxMenu();
  if (i < 0 || i >= tracks.length) return;
  Call.ByID(MID.reveal, tracks[i].path).catch(() => {});
}

// 设为正在播放：立即播放该曲目（current 与 selected 同步到 i）
function setAsPlaying() {
  const i = ctxTarget;
  closeCtxMenu();
  if (i < 0 || i >= tracks.length) return;
  playIndex(i);
}

// 下一首播放：把该曲目移动到当前正在播放的下一首位置，不打断播放
function playNextReady() {
  const i = ctxTarget;
  closeCtxMenu();
  if (i < 0 || i >= tracks.length || current < 0 || i === current) return;
  const cur = current;
  const wasSel = (selected === i);
  const t = tracks[i];
  tracks.splice(i, 1);                                  // 取出该曲
  let c = cur; if (i < c) c--;                          // 移除后 current 的新位置
  let s = selected === -1 ? -1 : (selected - (i < selected ? 1 : 0)); // 移除后 selected 的新位置
  const p = c + 1;                                      // 插到当前播放之后
  tracks.splice(p, 0, t);
  if (wasSel) s = p;
  else if (s >= p) s++;
  current = c;
  selected = s;
  renderQueue();
  persistTracks();
}

ctxSetPlayingBtn.addEventListener("click", setAsPlaying);
ctxPlayNextBtn.addEventListener("click", playNextReady);

// ===== 详细信息对话框 =====
const propsMask = document.getElementById("propsMask");
function setProp(id, val) { document.getElementById(id).textContent = val || "—"; }
function fmtBytes(n) {
  if (n == null) return "—";
  const units = ["B", "KB", "MB", "GB"];
  let v = n, u = 0;
  while (v >= 1024 && u < units.length - 1) { v /= 1024; u++; }
  return (u === 0 ? v : v.toFixed(1)) + " " + units[u];
}
function openProps() {
  const i = ctxTarget;
  closeCtxMenu();
  if (i < 0 || i >= tracks.length) return;
  const t = tracks[i];
  setProp("pTitle", t.title);
  setProp("pArtist", t.artist);
  setProp("pAlbum", t.album);
  setProp("pAlbumArtist", t.albumArtist);
  setProp("pGenre", t.genre);
  setProp("pTrackNo", t.trackNo ? (t.trackNo + (t.trackTotal ? " / " + t.trackTotal : "")) : "");
  setProp("pYear", t.year ? String(t.year) : "");
  setProp("pDuration", fmtTime(t.duration));
  setProp("pFormat", t.format ? t.format.toUpperCase() : "");
  setProp("pBitDepth", t.bitsPerSample ? t.bitsPerSample + " bit" : "");
  setProp("pBitrate", t.bitrate ? t.bitrate + " kbps" : "");
  setProp("pSample", fmtSampleRate(t.sampleRate));
  setProp("pChannels", t.channels === 2 ? translate("chStereo") : (t.channels === 1 ? translate("chMono") : (t.channels ? t.channels + " " + translate("chCount") : "")));
  setProp("pSize", "");
  setProp("pModTime", "");
  let pathDisp = t.path || "";
  if (t.archive && t.entry) pathDisp += "|" + t.entry;
  document.getElementById("pPath").textContent = pathDisp + (t.cueOffset ? "  [CUE 偏移 +" + t.cueOffset + "s]" : "");
  const coverImg = document.getElementById("propsCover");
  coverImg.removeAttribute("src");
  coverImg.onerror = () => { coverImg.removeAttribute("src"); };
  coverImg.src = coverUrl(t);
  Call.ByID(MID.fileInfo, t.path).then(info => {
    if (info) { setProp("pSize", fmtBytes(info.sizeBytes)); setProp("pModTime", info.modTime); }
  }).catch(() => {});
  propsMask.classList.add("open");
}
function closeProps() { propsMask.classList.remove("open"); }
ctxPropsBtn.addEventListener("click", openProps);
document.getElementById("btnPropsClose").addEventListener("click", closeProps);
propsMask.addEventListener("click", (e) => { if (e.target === propsMask) closeProps(); });

// ===== 导出歌曲列表（右键菜单） =====
document.getElementById("ctxExport").addEventListener("click", () => {
  closeCtxMenu();
  exportPlaylist();
});
function exportPlaylist() {
  if (!tracks.length) { notify(t('exportEmpty')); return; }
  // 生成 M3U 播放列表：每首歌曲 #EXTINF（时长 + 标题/艺术家）+ 文件路径
  let lines = ["#EXTM3U"];
  for (const tr of tracks) {
    const title = tr.title || tr.path || "未命名";
    const artist = tr.artist || translate("unknownArtist");
    lines.push("#EXTINF:" + Math.round(tr.duration || 0) + "," + title + " - " + artist);
    lines.push(tr.path || "");
  }
  const content = lines.join("\n") + "\n";
  try {
    const blob = new Blob([content], { type: "audio/x-mpegurl" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "歌曲列表.m3u";
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    notify(t('exportM3UDone',{n:tracks.length}));
  } catch (e) {
    notify(t('exportFail'));
  }
}

// ===== 导出 MP3 =====
document.getElementById("ctxExportMP3").addEventListener("click", () => {
  const i = ctxTarget;
  closeCtxMenu();
  if (i < 0 || i >= tracks.length) return;
  const t = tracks[i];
  // 右键目标在多选集合内且选中了多首 → 批量导出整个集合
  if (selTracks.size > 1 && selTracks.has(t)) {
    exportBatchMP3([...selTracks]);
    return;
  }
  exportTrackMP3(t);
});
async function exportTrackMP3(t) {
  if (!t || !t.path) return;
  let dest;
  try {
    // 1) 先弹"另存为"对话框选目标路径（Go 端同步弹框），取消则直接结束不提示
    dest = await Call.ByID(MID.pickMP3Path, t);
    if (!dest) return;
  } catch (e) {
    notify(translate("exportMP3Fail") + "：" + (e && e.message ? e.message : ""));
    return;
  }
  // 2) 选中后进入进度条模式（total=1），由 mp3-export-progress 事件驱动
  exportProgActive = true;
  showExportProgress(translate("exporting") + " 1/1…", 0);
  try {
    await Call.ByID(MID.exportMP3To, t, dest);
  } catch (e) {
    hideExportProgress();
    if (exportWasCancelled) { notify("已中止导出"); }
    else { notify(translate("exportMP3Fail") + "：" + (e && e.message ? e.message : "")); }
    exportWasCancelled = false;
    return;
  } finally {
    exportProgActive = false;
    setTimeout(hideExportProgress, 400);
  }
  notify(translate("exportMP3Done") + "：" + dest);
}

// 独立进度条模式：notify 默认 2s 后消失；导出进度由事件持续刷新，避免自动关闭
let exportProgActive = false;
let exportWasCancelled = false;
function showExportProgress(text, pct) {
  const el = document.getElementById("toast");
  if (!el) return;
  // 强制可见：不依赖 .show 类与主题，直接用内联样式抬高层级强制呈现，
  // 避免被深色动态封面等覆盖层遮挡（未播放/播放封面状态下均可正常显示进度）。
  el.style.opacity = "1";
  el.style.visibility = "visible";
  el.style.pointerEvents = "auto";
  el.style.zIndex = "9999";
  el.classList.add("show");
  const pctStr = Math.round(Math.max(0, Math.min(1, pct)) * 100) + "%";
  // toast 可能被 notify 用 textContent 清空过结构，此时整体重建
  if (!el.dataset.exportBar) {
    el.dataset.exportBar = "1";
    el.innerHTML = "";
    const head = document.createElement("span");
    head.className = "toast-export-head";
    const txt = document.createElement("span");
    txt.className = "toast-text";
    head.appendChild(txt);
    const row = document.createElement("div");
    row.className = "toast-bar-row";
    const b = document.createElement("div");
    b.className = "toast-bar-wrap";
    const fill = document.createElement("div");
    fill.className = "toast-bar-fill";
    fill.style.width = pctStr;
    b.appendChild(fill);
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "toast-cancel-btn";
    btn.setAttribute("aria-label", "cancel");
    btn.addEventListener("click", () => {
      exportWasCancelled = true;
      hideExportProgress();
      Call.ByID(MID.cancelMP3Export).catch(() => {});
    });
    row.appendChild(b);
    row.appendChild(btn);
    el.append(head, row);
  }
  const txt = el.querySelector(".toast-text");
  if (txt) txt.textContent = text;
  const fill = el.querySelector(".toast-bar-fill");
  if (fill) fill.style.width = pctStr;
}
function hideExportProgress() {
  exportProgActive = false;
  const el = document.getElementById("toast");
  if (!el) return;
  // 撤销 showExportProgress 强加的可见内联样式与层级，恢复默认隐藏状态。
  // 必须无条件清理：否则 toast 被 notify 替换成结果文本后仍残留内联 opacity=1，
  // 会导致导出完成的气泡一直不消失。
  el.style.opacity = "";
  el.style.visibility = "";
  el.style.pointerEvents = "";
  el.style.zIndex = "";
  delete el.dataset.exportBar;
  // 若仍是进度条形态则收起；若已被 notify 换成文本，则交给 notify 自身的 2s 计时消失。
  if (!el.querySelector(".toast-bar-wrap")) return;
  el.classList.remove("show");
}
async function exportBatchMP3(list) {
  const arr = list.filter(t => t && t.path);
  if (!arr.length) return;
  let dir;
  try {
    dir = await Call.ByID(MID.pickMP3Dir);
  } catch (e) {
    notify(t('pickDirFail') + "：" + (e && e.message ? e.message : ""));
    return;
  }
  if (!dir) return; // 用户取消
  exportProgActive = true;
  showExportProgress(t('exporting') + " 0/" + arr.length + "…", 0);
  let res;
  try {
    res = await Call.ByID(MID.exportMP3Batch, arr, dir);
  } catch (e) {
    hideExportProgress();
    notify(t('exportBatchFail') + "：" + (e && e.message ? e.message : ""));
    return;
  } finally {
    exportProgActive = false;
    setTimeout(hideExportProgress, 400);
  }
  if (exportWasCancelled) {
    exportWasCancelled = false;
    notify("已中止导出");
  } else if (res && res.failed > 0) {
    notify(t('exportBatchDone',{ok:res.ok,failed:res.failed}) + (res.err ? "（" + res.err + "）" : ""));
  } else {
    notify(t('exportBatchDone2',{n:(res ? res.ok : arr.length)}) + " " + dir);
  }
}

document.addEventListener("click", (e) => {
  const plm = document.getElementById("plMenu");
  if (plm && !plm.contains(e.target)) closePlMenu();
  if (grpMenuEl && !grpMenuEl.contains(e.target)) closeGrpMenu();
  if (lyrMenuEl && !lyrMenuEl.contains(e.target)) closeLyrMenu();
  if (ctxMenuEl && !ctxMenuEl.contains(e.target)) closeCtxMenu();
  const fcm = fCtxMenuEl();
  if (fcm && !fcm.classList.contains("hidden") && !fcm.contains(e.target)) closeFolderCtx();
});
document.addEventListener("contextmenu", (e) => {
  e.preventDefault(); // 阻止浏览器原生右键菜单（行/分组已在元素级 stopPropagation 并打开自定义菜单）
  closePlMenu();
  closeGrpMenu();
  closeCtxMenu();
  closeLyrMenu();
  closeFolderCtx();
});
window.addEventListener("blur", () => { closePlMenu(); closeGrpMenu(); closeCtxMenu(); closeLyrMenu(); closeFolderCtx(); });

// ===== 设置窗口（模态） =====
const settingsMask = document.getElementById("settingsMask");
function openSettings() {
  // 载入当前设置到控件
  document.getElementById("setLeftWidth").value = currentLeftW;
  document.getElementById("setLeftVal").textContent = currentLeftW + "%";
  document.getElementById("setVolume").value = Math.round((currentVolume || 0.8) * 100);
  document.getElementById("setVolVal").textContent = Math.round((currentVolume || 0.8) * 100);
  document.getElementById("setAutoPlay").checked = !!autoPlay;
  document.getElementById("setRememberPlay").checked = !!rememberPlay;
  document.getElementById("setWaveStyle").value = waveStyle;
  document.getElementById("setTheme").value = uiTheme;
  document.getElementById("setCoverStyle").value = coverStyle;
  document.getElementById("setOutputSampleRate").value = String(outputSampleRate);
  const _bufEl = document.getElementById("setAudioBufferMs");
  if (_bufEl) _bufEl.value = String(audioBufferMs);
  const _cueEl = document.getElementById("setCueLrcEncoding");
  if (_cueEl) _cueEl.value = cueLrcEncoding;
  Call.ByID(MID.getCloseToTray).then((on) => {
    document.getElementById("setCloseToTray").checked = !!on;
  });
  // 窗口尺寸档位回显
  Call.ByID(MID.getWinSize).then((size) => reflectWinSize(size || "medium"));
  loadAudioDeviceList();
  settingsMask.classList.add("open");
}

// 声卡输出设备：每次打开设置时重新枚举（设备可能热插拔），并回显已保存的选择
function loadAudioDeviceList() {
  const sel = document.getElementById("setAudioDevice");
  if (!sel) return;
  Promise.all([
    Call.ByID(MID.getAudioDevices).catch(() => []),
    Call.ByID(MID.getAudioDevice).catch(() => ""),
  ]).then(([devices, savedID]) => {
    sel.innerHTML = "";
    const optDef = document.createElement("option");
    optDef.value = "";
    optDef.textContent = t('optDeviceDefault');
    optDef.dataset.i18n = 'optDeviceDefault';
    sel.appendChild(optDef);
    let found = savedID === "";
    (devices || []).forEach((d) => {
      const opt = document.createElement("option");
      opt.value = d.id;
      opt.textContent = d.name + (d.isDefault ? "（系统默认）" : "");
      if (d.id === savedID) found = true;
      sel.appendChild(opt);
    });
    // 已保存的设备当前不可用（如已拔出）时保留占位项，避免用户误以为选择丢失
    if (!found) {
      const opt = document.createElement("option");
      opt.value = savedID;
      opt.textContent = "已保存设备（未连接）";
      sel.appendChild(opt);
    }
    sel.value = savedID || "";
    loadAudioMode();
  });
}
// 回显当前输出设备的共享/独占模式（后端返回实际生效值，可能因降级与请求不符）
function loadAudioMode() {
  const sel = document.getElementById("setAudioMode");
  // macOS / Linux 无此设置，已隐藏该行，无需也不应回显
  if (!sel || !IS_WINDOWS) return;
  Call.ByID(MID.getAudioMode).then((exclusive) => {
    sel.value = exclusive ? "exclusive" : "shared";
  }).catch(() => { sel.value = "shared"; });
}
document.getElementById("setAudioDevice").addEventListener("change", function () {
  // 后端保存并立即无缝切换输出设备（播放不中断）
  Call.ByID(MID.setAudioDevice, this.value).catch(() => {});
  // 切换设备后刷新该设备的共享/独占模式回显
  setTimeout(loadAudioMode, 60);
});
document.getElementById("setAudioMode").addEventListener("change", function () {
  const exclusive = this.value === "exclusive";
  Call.ByID(MID.setAudioMode, exclusive).then((res) => {
    // res = [实际生效独占状态, 提示信息]；降级或成功均有提示
    if (res && Array.isArray(res) && res[1]) {
      notify(res[1]);
    }
    loadAudioMode();
  }).catch(() => { loadAudioMode(); });
});
function closeSettings() { settingsMask.classList.remove("open"); }

document.getElementById("btnSettingsClose").addEventListener("click", closeSettings);
settingsMask.addEventListener("mousedown", (e) => { if (e.target === settingsMask) closeSettings(); });

// ===== 关于对话框 =====
const aboutMask = document.getElementById("aboutMask");
function openAbout() { aboutMask.classList.add("open"); Call.ByID(MID.appVer).then(v => { const el = document.getElementById("aboutVersion"); if (el && v) el.textContent = t('aboutVer',{v:v}); }).catch(() => {}); }
function closeAbout() { aboutMask.classList.remove("open"); }
document.getElementById("btnAboutClose").addEventListener("click", closeAbout);
aboutMask.addEventListener("mousedown", (e) => { if (e.target === aboutMask) closeAbout(); });

// 关于对话框右下角图标：GitHub 问题反馈 / 支持作者（咖啡）。
// data-url 为空表示占位（爱发电链接尚未接入），点击不动作、仅悬浮提示。
document.getElementById("aboutMask").addEventListener("click", (e) => {
  const link = e.target.closest(".about-link");
  if (!link) return;
  const url = link.getAttribute("data-url") || "";
  if (!url) return;
  e.preventDefault();
  if (Call && MID.openURL) Call.ByID(MID.openURL, url).catch(() => {});
});

// 布局：左侧宽度
let currentLeftW = parseInt(localStorage.getItem("orin.leftW") || "40", 10);
document.documentElement.style.setProperty("--left-w", currentLeftW + "%");
document.getElementById("setLeftWidth").addEventListener("input", function () {
  currentLeftW = parseInt(this.value, 10);
  document.getElementById("setLeftVal").textContent = currentLeftW + "%";
  document.documentElement.style.setProperty("--left-w", currentLeftW + "%");
  saveAllSettings();
  resizeWave();
});
// 窗口大小（界面尺寸）六档选择——整体缩放界面（图片/字体/控件/间距等比缩放）
const WIN_SCALE = { xxsmall: 0.7, xsmall: 0.8, small: 0.9, medium: 1.0, large: 1.1, xlarge: 1.2 };
const WIN_VALS = { xxsmall: 0, xsmall: 1, small: 2, medium: 3, large: 4, xlarge: 5 };
const WIN_KEYS = { xxsmall: "winXXS", xsmall: "winXS", small: "winS", medium: "winM", large: "winL", xlarge: "winXL" };
function winSizeName(size) { return t(WIN_KEYS[size] || "winS"); }
function applyUiScale(size) {
  const s = WIN_SCALE[size] || 1;
  document.documentElement.style.setProperty("--ui-scale", s);
  // 触发布局的 rem/实测缩放重算（波形等基于像素的绘制按需刷新）
  requestAnimationFrame(() => resizeWave && resizeWave());
}
function reflectWinSize(size) {
  const slider = document.getElementById("setWinSize");
  if (slider) slider.value = WIN_VALS[size] ?? 2;
  const valEl = document.getElementById("setWinVal");
  if (valEl) valEl.textContent = winSizeName(size);
  applyUiScale(size);
}
// 档位切换时先淡出遮住窗口尺寸+zoom 的突变，应用后再淡入，避免界面闪动
let winFading = false;
function fadeApplyWinSize(size) {
  if (winFading) return;
  winFading = true;
  document.body.classList.add("ui-scaling");
  setTimeout(() => {
    reflectWinSize(size);
    Call.ByID(MID.setWinSize, size);
    setTimeout(() => { document.body.classList.remove("ui-scaling"); winFading = false; }, 220);
  }, 140);
}
const winSlider = document.getElementById("setWinSize");
if (winSlider) {
  // 拖动过程中只更新右侧档位文字，松手（change）才统一应用，避免逐级频闪
  winSlider.addEventListener("input", function () {
    const size = Object.keys(WIN_VALS).find((k) => WIN_VALS[k] === +this.value) || "medium";
    const valEl = document.getElementById("setWinVal");
    if (valEl) valEl.textContent = winSizeName(size);
  });
  winSlider.addEventListener("change", function () {
    const size = Object.keys(WIN_VALS).find((k) => WIN_VALS[k] === +this.value) || "medium";
    fadeApplyWinSize(size);
  });
}
// 音量（同步到设置窗口）
document.getElementById("setVolume").addEventListener("input", function () {
  const v = parseInt(this.value, 10);
  document.getElementById("setVolVal").textContent = v;
  currentVolume = v / 100;
  Call.ByID(MID.setVolume, currentVolume);
  const vol = document.getElementById("vol");
  vol.value = v; vol.style.setProperty("--val", v + "%");
  saveVolumeDebounced();
});
// 自动播放开关（打开程序后自动开始播放）
document.getElementById("setAutoPlay").addEventListener("change", function () {
  autoPlay = this.checked;
  saveAllSettings();
});
// 记住上次播放状态开关（下次启动恢复曲目与进度，默认关）
document.getElementById("setRememberPlay").addEventListener("change", function () {
  rememberPlay = this.checked;
  saveAllSettings();
});
// 点击关闭按钮：退出程序 / 最小化到系统托盘
document.getElementById("setCloseToTray").addEventListener("change", function () {
  Call.ByID(MID.setCloseToTray, this.checked);
});
// 频谱样式切换（即时生效，持久化）
document.getElementById("setWaveStyle").addEventListener("change", function () {
  waveStyle = this.value;
  saveAllSettings();
});
// 主题切换（深色/浅色，即时生效，持久化）
document.getElementById("setTheme").addEventListener("change", function () {
  applyUIMode(this.value);
  saveAllSettings();
});
// 输出采样率切换：先同步写盘（确保引擎读到新值），再立即重载当前轨道生效
document.getElementById("setOutputSampleRate").addEventListener("change", async function () {
  outputSampleRate = parseInt(this.value, 10) || 0;
  try { localStorage.setItem("orin.outputSampleRate", String(outputSampleRate)); } catch (_) {}
  try {
    if (Call) {
      await Call.ByID(MID.setSettings, settingsPayload());
      await Call.ByID(MID.applyOutputSampleRate);
    }
  } catch (_) {}
});
// 音频缓冲切换：更新配置后重载当前轨道生效（大缓冲对驱动不稳声卡的独占输出防欠载）
(function () {
  const el = document.getElementById("setAudioBufferMs");
  if (el) el.addEventListener("change", async function () {
    audioBufferMs = parseInt(this.value, 10) || 300;
    try { localStorage.setItem("orin.audioBufferMs", String(audioBufferMs)); } catch (_) {}
    try {
      if (Call) {
        await Call.ByID(MID.setSettings, settingsPayload());
        await Call.ByID(MID.applyOutputSampleRate); // Reload 会用新缓冲重建播放器
      }
    } catch (_) {}
  });
})();
// CUE / LRC 编码切换：仅持久化，下次解析 CUE/LRC 时生效
(function () {
  const el = document.getElementById("setCueLrcEncoding");
  if (el) el.addEventListener("change", function () {
    const v = el.value || "auto";
    cueLrcEncoding = v;
    try { localStorage.setItem("orin.cueLrcEncoding", v); } catch (_) {}
    saveAllSettings();
  });
})();
// 唱片封面样式切换（静态/动态，即时生效，持久化）
document.getElementById("setCoverStyle").addEventListener("change", function () {
  applyCoverStyle(this.value);
  saveAllSettings();
});
// 语言切换
const _setLangEl = document.getElementById("setLang");
if (_setLangEl) _setLangEl.addEventListener("change", function () {
  uiLang = this.value;
  try { localStorage.setItem("orin.lang", uiLang); } catch (_) {}
  // 通知后端当前语言，用于动态重建系统托盘右键菜单文案
  if (typeof Call !== "undefined" && Call && MID.setLang) { try { Call.ByID(MID.setLang, uiLang); } catch (_) {} }
  applyLocale();
  if (typeof renderQueue === "function") { try { renderQueue(); } catch (_) {} }
  saveAllSettings();
});

document.addEventListener("keydown", (e) => {
  const t = e.target;
  const inInput = t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable);
  if (inInput) return;
  if ((e.ctrlKey || e.metaKey) && e.code === "KeyO") {
    e.preventDefault();
    if (e.shiftKey) pickAndOpenFolder(); else pickAndOpenFiles();
  }
  // Ctrl+A：播放列表全选（输入框内交还给浏览器原生全选）
  if ((e.ctrlKey || e.metaKey) && e.code === "KeyA") {
    e.preventDefault();
    selTracks.clear();
    tracks.forEach((t) => selTracks.add(t));
    updatePlayingMarks();
  }
});

init();
