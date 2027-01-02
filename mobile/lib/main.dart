import 'dart:async';
import 'dart:io';

import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import 'core/controller_session.dart';
import 'core/host_engine.dart';
import 'core/wire_stream.dart';
import 'ui/remote_session_screen.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(const PulseDeskMobileApp());
}

class PulseDeskMobileApp extends StatefulWidget {
  final MobileHostEngine? injectedEngine;

  const PulseDeskMobileApp({super.key, this.injectedEngine});

  @override
  State<PulseDeskMobileApp> createState() => _PulseDeskMobileAppState();
}

class _PulseDeskMobileAppState extends State<PulseDeskMobileApp>
    with WidgetsBindingObserver {
  late final MobileHostEngine _engine;
  late final bool _ownsEngine;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _ownsEngine = widget.injectedEngine == null;
    _engine = widget.injectedEngine ?? MobileHostEngine();
    unawaited(_engine.initialize());
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    if (_ownsEngine) {
      _engine.dispose();
    }
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed && _engine.isInitialized) {
      unawaited(_engine.refreshPlatformStatus());
    }
  }

  @override
  Widget build(BuildContext context) {
    const bgDark = Color(0xFF0C1117);
    const cardDark = Color(0xFF151D27);
    const teal = Color(0xFF14B8A6);

    return MaterialApp(
      title: 'PulseDesk',
      debugShowCheckedModeBanner: false,
      theme: ThemeData(
        brightness: Brightness.dark,
        useMaterial3: true,
        scaffoldBackgroundColor: bgDark,
        colorScheme: ColorScheme.fromSeed(
          seedColor: teal,
          brightness: Brightness.dark,
          surface: cardDark,
        ),
        cardTheme: CardThemeData(
          color: cardDark,
          elevation: 0,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(16),
            side: const BorderSide(color: Color(0xFF223041)),
          ),
        ),
        inputDecorationTheme: InputDecorationTheme(
          filled: true,
          fillColor: const Color(0xFF0F161E),
          border: OutlineInputBorder(
            borderRadius: BorderRadius.circular(12),
            borderSide: const BorderSide(color: Color(0xFF263547)),
          ),
        ),
      ),
      home: PulseDeskHomeShell(engine: _engine),
    );
  }
}

class PulseDeskHomeShell extends StatefulWidget {
  final MobileHostEngine engine;

  const PulseDeskHomeShell({super.key, required this.engine});

  @override
  State<PulseDeskHomeShell> createState() => _PulseDeskHomeShellState();
}

class _PulseDeskHomeShellState extends State<PulseDeskHomeShell> {
  int _tabIndex = 0;

  // Controller tab controllers
  final TextEditingController _targetIdCtrl = TextEditingController();
  final TextEditingController _targetPassCtrl = TextEditingController();
  String _selectedMode = 'desktop';
  bool _connecting = false;
  Map<String, bool> _onlineMap = const {};
  Timer? _onlinePollTimer;

  // Host tab fixed password controller
  final TextEditingController _fixedPassCtrl = TextEditingController();

  // Routing tab controllers
  final TextEditingController _customIdCtrl = TextEditingController();
  final TextEditingController _customRelayCtrl = TextEditingController();
  final TextEditingController _customKeyCtrl = TextEditingController();
  bool _routingLoadedIntoFields = false;

  MobileHostEngine get _eng => widget.engine;

  @override
  void initState() {
    super.initState();
    _eng.addListener(_onEngineChanged);
    _onlinePollTimer = Timer.periodic(const Duration(seconds: 12), (_) {
      unawaited(_refreshFavoritesOnline());
    });
  }

  @override
  void dispose() {
    _onlinePollTimer?.cancel();
    _eng.removeListener(_onEngineChanged);
    _targetIdCtrl.dispose();
    _targetPassCtrl.dispose();
    _fixedPassCtrl.dispose();
    _customIdCtrl.dispose();
    _customRelayCtrl.dispose();
    _customKeyCtrl.dispose();
    super.dispose();
  }

  void _onEngineChanged() {
    if (!mounted) return;
    if (_eng.isInitialized && !_routingLoadedIntoFields) {
      _routingLoadedIntoFields = true;
      final cfg = _eng.configStore.config;
      _customIdCtrl.text = cfg.customIdServer;
      _customRelayCtrl.text = cfg.customRelayServer;
      _customKeyCtrl.text = cfg.customServerKey;
      unawaited(_refreshFavoritesOnline());
    }
    setState(() {});
  }

  Future<void> _refreshFavoritesOnline() async {
    if (!_eng.isInitialized) return;
    final favs = _eng.configStore.config.favorites;
    if (favs.isEmpty) return;
    final ids = favs.map((f) => f.id).toList();
    final res = await _eng.queryOnlineMerged(ids);
    if (!mounted) return;
    final next = <String, bool>{};
    for (var i = 0; i < ids.length && i < res.length; i++) {
      next[ids[i]] = res[i];
    }
    setState(() => _onlineMap = next);
  }

  Future<void> _connectToRemote() async {
    if (_connecting) return;
    final rawId = normalizeId(_targetIdCtrl.text);
    final pass = _targetPassCtrl.text.trim();
    if (rawId.length < 6) {
      _toast('请输入有效的 9 位设备识别码');
      return;
    }
    if (pass.isEmpty) {
      _toast('请输入对方设备的访问密码');
      return;
    }

    setState(() => _connecting = true);
    try {
      final session = await MobileControllerSession.connect(
        hostEngine: _eng,
        targetId: rawId,
        password: pass,
        mode: _selectedMode,
      );
      if (!mounted) {
        await session.close();
        return;
      }
      await Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (_) => RemoteSessionScreen(
            session: session,
            localSharedFilesDir: _eng.sharedFilesDir,
          ),
        ),
      );
      unawaited(_eng.refreshInboxEntries());
    } catch (e) {
      if (mounted) _toast('连接失败: $e');
    } finally {
      if (mounted) setState(() => _connecting = false);
    }
  }

  void _toast(String msg) {
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(msg)));
  }

  Future<void> _promptAddFavorite() async {
    final idCtrl = TextEditingController(text: _targetIdCtrl.text);
    final aliasCtrl = TextEditingController();
    try {
      await showDialog<void>(
        context: context,
        builder: (ctx) => AlertDialog(
          title: const Text('添加常用设备到地址簿'),
          content: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              TextField(
                controller: idCtrl,
                keyboardType: TextInputType.number,
                decoration: const InputDecoration(labelText: '9 位设备识别码'),
              ),
              const SizedBox(height: 10),
              TextField(
                controller: aliasCtrl,
                decoration: const InputDecoration(
                  labelText: '备注名称 (例如：家里电脑 / 备用安卓)',
                ),
              ),
            ],
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.of(ctx).pop(),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () async {
                await _eng.configStore.upsertFavorite(
                  idCtrl.text,
                  aliasCtrl.text,
                );
                if (ctx.mounted) Navigator.of(ctx).pop();
                await _refreshFavoritesOnline();
                if (mounted) setState(() {});
              },
              child: const Text('保存 (不存密码)'),
            ),
          ],
        ),
      );
    } finally {
      idCtrl.dispose();
      aliasCtrl.dispose();
    }
  }

  Widget _buildControllerTab() {
    final cfg = _eng.configStore.config;
    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                const Row(
                  children: [
                    Icon(Icons.cast_connected, color: Color(0xFF14B8A6)),
                    SizedBox(width: 8),
                    Text(
                      '发起远程控制 (控制电脑 / 安卓 / iOS)',
                      style: TextStyle(
                        fontSize: 16,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 14),
                TextField(
                  key: const Key('input-target-id'),
                  controller: _targetIdCtrl,
                  keyboardType: TextInputType.number,
                  style: const TextStyle(
                    fontSize: 18,
                    fontWeight: FontWeight.w700,
                    letterSpacing: 1.4,
                  ),
                  decoration: const InputDecoration(
                    labelText: '伙伴设备 9 位识别码',
                    hintText: '例如 123 456 789',
                    prefixIcon: Icon(Icons.tag),
                  ),
                ),
                const SizedBox(height: 12),
                TextField(
                  key: const Key('input-target-pass'),
                  controller: _targetPassCtrl,
                  obscureText: true,
                  decoration: const InputDecoration(
                    labelText: '访问密码 (端到端 PBKDF2 验证)',
                    prefixIcon: Icon(Icons.key),
                  ),
                ),
                const SizedBox(height: 12),
                Wrap(
                  spacing: 8,
                  runSpacing: 8,
                  children: [
                    for (final m in const [
                      ('desktop', '远程控制', Icons.screenshot_monitor),
                      ('files', '文件传输', Icons.folder_outlined),
                      ('terminal', '远程终端', Icons.terminal),
                      ('view', '仅观看', Icons.visibility_outlined),
                    ])
                      ChoiceChip(
                        avatar: Icon(m.$3, size: 16),
                        label: Text(m.$2),
                        selected: _selectedMode == m.$1,
                        onSelected: (_) => setState(() => _selectedMode = m.$1),
                      ),
                  ],
                ),
                const SizedBox(height: 16),
                FilledButton.icon(
                  key: const Key('btn-connect-remote'),
                  onPressed: _connecting ? null : _connectToRemote,
                  style: FilledButton.styleFrom(
                    minimumSize: const Size.fromHeight(48),
                    backgroundColor: const Color(0xFF14B8A6),
                    foregroundColor: const Color(0xFF042F2E),
                  ),
                  icon: _connecting
                      ? const SizedBox(
                          width: 18,
                          height: 18,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        )
                      : const Icon(Icons.bolt),
                  label: Text(
                    _connecting ? '正在建立 E2EE 加密会话...' : '立即连接远程设备',
                    style: const TextStyle(
                      fontSize: 15,
                      fontWeight: FontWeight.w700,
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
        const SizedBox(height: 14),
        Row(
          mainAxisAlignment: MainAxisAlignment.spaceBetween,
          children: [
            const Text(
              '常用设备地址簿',
              style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700),
            ),
            TextButton.icon(
              onPressed: _promptAddFavorite,
              icon: const Icon(Icons.add, size: 18),
              label: const Text('添加设备'),
            ),
          ],
        ),
        if (cfg.favorites.isEmpty)
          const Card(
            child: Padding(
              padding: EdgeInsets.all(16),
              child: Text(
                '暂无收藏设备。可点击「添加设备」保存在线状态监控（为保障安全，从不保存密码）。',
                style: TextStyle(fontSize: 13, color: Colors.white60),
              ),
            ),
          )
        else
          for (final fav in cfg.favorites)
            Card(
              margin: const EdgeInsets.only(bottom: 8),
              child: ListTile(
                leading: Icon(
                  Icons.circle,
                  size: 12,
                  color: _onlineMap[fav.id] == true
                      ? const Color(0xFF10B981)
                      : Colors.white24,
                ),
                title: Text(fav.alias),
                subtitle: Text(
                  '${formatId(fav.id)} · ${_onlineMap[fav.id] == true ? "在线" : "离线/待查"}',
                ),
                onTap: () => setState(() => _targetIdCtrl.text = formatId(fav.id)),
                trailing: IconButton(
                  icon: const Icon(Icons.delete_outline, size: 20),
                  onPressed: () async {
                    await _eng.configStore.removeFavorite(fav.id);
                    if (mounted) setState(() {});
                  },
                ),
              ),
            ),
        if (cfg.recents.isNotEmpty) ...[
          const SizedBox(height: 14),
          const Text(
            '最近连接记录',
            style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700),
          ),
          const SizedBox(height: 8),
          for (final rec in cfg.recents.take(5))
            Card(
              margin: const EdgeInsets.only(bottom: 8),
              child: ListTile(
                dense: true,
                leading: const Icon(Icons.history, color: Color(0xFF14B8A6)),
                title: Text(formatId(rec.id)),
                subtitle: Text('${rec.mode} · ${rec.transport.toUpperCase()}'),
                trailing: const Text('填入识别码'),
                onTap: () => setState(() => _targetIdCtrl.text = formatId(rec.id)),
              ),
            ),
        ],
      ],
    );
  }

  Widget _buildHostTab() {
    final status = _eng.platformStatus;
    final formattedId = formatId(_eng.identity.id);
    final isIos = Platform.isIOS || status.os == 'ios';

    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        if (_eng.activeSessions.isNotEmpty)
          Card(
            color: const Color(0xFF2C1619),
            margin: const EdgeInsets.only(bottom: 14),
            child: Padding(
              padding: const EdgeInsets.all(14),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Text(
                    '当前有 ${_eng.activeSessions.length} 个远程主控正在连接本机',
                    style: const TextStyle(
                      fontWeight: FontWeight.w700,
                      color: Color(0xFFFCA5A5),
                    ),
                  ),
                  const SizedBox(height: 8),
                  for (final s in _eng.activeSessions)
                    Text(
                      '• ${s.remoteAddr} (${s.transport.toUpperCase()} / ${s.mode})',
                      style: const TextStyle(fontSize: 12.5),
                    ),
                  const SizedBox(height: 10),
                  FilledButton.icon(
                    style: FilledButton.styleFrom(
                      backgroundColor: Colors.redAccent,
                      foregroundColor: Colors.white,
                    ),
                    onPressed: () => unawaited(_eng.kickAll()),
                    icon: const Icon(Icons.power_settings_new),
                    label: const Text('一键断开所有远程控制'),
                  ),
                ],
              ),
            ),
          ),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                const Row(
                  children: [
                    Icon(Icons.phone_android, color: Color(0xFF14B8A6)),
                    SizedBox(width: 8),
                    Text(
                      '允许电脑或其他手机远程控制本机',
                      style: TextStyle(
                        fontSize: 16,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 16),
                const Text(
                  '本机 9 位设备识别码',
                  style: TextStyle(fontSize: 12.5, color: Colors.white60),
                ),
                Row(
                  children: [
                    Expanded(
                      child: SelectableText(
                        formattedId,
                        key: const Key('host-device-id'),
                        style: const TextStyle(
                          fontSize: 28,
                          fontWeight: FontWeight.w800,
                          letterSpacing: 2,
                          color: Color(0xFF2DD4BF),
                        ),
                      ),
                    ),
                    IconButton(
                      tooltip: '复制识别码',
                      icon: const Icon(Icons.copy),
                      onPressed: () {
                        Clipboard.setData(ClipboardData(text: _eng.identity.id));
                        _toast('已复制本机识别码');
                      },
                    ),
                  ],
                ),
                const Divider(height: 22),
                const Text(
                  '临时访问密码 (一次一密 · 端到端加密校验)',
                  style: TextStyle(fontSize: 12.5, color: Colors.white60),
                ),
                Row(
                  children: [
                    Expanded(
                      child: SelectableText(
                        _eng.tempPass,
                        key: const Key('host-temp-pass'),
                        style: const TextStyle(
                          fontSize: 22,
                          fontWeight: FontWeight.w700,
                          letterSpacing: 3,
                        ),
                      ),
                    ),
                    IconButton(
                      tooltip: '刷新密码',
                      icon: const Icon(Icons.refresh),
                      onPressed: _eng.refreshTempPass,
                    ),
                    IconButton(
                      tooltip: '复制识别码与密码',
                      icon: const Icon(Icons.share_outlined),
                      onPressed: () {
                        Clipboard.setData(
                          ClipboardData(
                            text: 'PulseDesk 识别码: $formattedId\n访问密码: ${_eng.tempPass}',
                          ),
                        );
                        _toast('已复制识别码与访问密码');
                      },
                    ),
                  ],
                ),
              ],
            ),
          ),
        ),
        const SizedBox(height: 14),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Text(
                  isIos ? 'iOS 屏幕共享与文件被控授权' : '安卓双向远控系统授权 (两步开启)',
                  style: const TextStyle(
                    fontSize: 15,
                    fontWeight: FontWeight.w700,
                  ),
                ),
                const SizedBox(height: 12),
                ListTile(
                  contentPadding: EdgeInsets.zero,
                  leading: Icon(
                    status.screenCaptureActive
                        ? Icons.check_circle
                        : Icons.radio_button_unchecked,
                    color: status.screenCaptureActive
                        ? const Color(0xFF10B981)
                        : Colors.amber,
                  ),
                  title: Text(
                    isIos ? '1. ReplayKit 屏幕实时直播' : '1. 屏幕画面共享 (MediaProjection)',
                  ),
                  subtitle: Text(
                    status.screenCaptureActive
                        ? '已开启屏幕实时采集推流'
                        : '开启后主控端电脑/手机才能实时看到本机屏幕画面',
                    style: const TextStyle(fontSize: 12),
                  ),
                  trailing: status.screenCaptureActive
                      ? OutlinedButton(
                          onPressed: () => unawaited(_eng.stopMobileScreenShare()),
                          child: const Text('停止共享'),
                        )
                      : FilledButton(
                          onPressed: () =>
                              unawaited(_eng.startMobileScreenShare()),
                          child: const Text('开启共享'),
                        ),
                ),
                if (!isIos) ...[
                  const Divider(),
                  ListTile(
                    contentPadding: EdgeInsets.zero,
                    leading: Icon(
                      status.accessibilityActive
                          ? Icons.check_circle
                          : Icons.radio_button_unchecked,
                      color: status.accessibilityActive
                          ? const Color(0xFF10B981)
                          : Colors.amber,
                    ),
                    title: const Text('2. 全局触控与按键注入 (无障碍服务)'),
                    subtitle: Text(
                      status.accessibilityActive
                          ? '已开启双向触控：允许远端点击、滑动、返回与桌面键控制本手机'
                          : '前往系统「无障碍 -> PulseDesk 远程触控服务」开启后即可被远程点击与滑动',
                      style: const TextStyle(fontSize: 12),
                    ),
                    trailing: OutlinedButton(
                      onPressed: () => unawaited(_eng.openAccessibilitySettings()),
                      child: Text(status.accessibilityActive ? '已授权' : '去开启'),
                    ),
                  ),
                ],
              ],
            ),
          ),
        ),
        const SizedBox(height: 14),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                const Text(
                  '安全与无人值守设置',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700),
                ),
                const SizedBox(height: 10),
                Row(
                  children: [
                    Expanded(
                      child: TextField(
                        controller: _fixedPassCtrl,
                        obscureText: true,
                        decoration: InputDecoration(
                          labelText: _eng.hasFixedPass
                              ? '固定密码已生效 (仅驻留内存)'
                              : '设置固定访问密码 (仅驻留内存)',
                          isDense: true,
                        ),
                      ),
                    ),
                    const SizedBox(width: 8),
                    OutlinedButton(
                      onPressed: () {
                        _eng.setFixedPass(_fixedPassCtrl.text);
                        _fixedPassCtrl.clear();
                        _toast(
                          _eng.hasFixedPass ? '固定访问密码已生效' : '已清除固定访问密码',
                        );
                      },
                      child: const Text('应用'),
                    ),
                  ],
                ),
                SwitchListTile(
                  contentPadding: EdgeInsets.zero,
                  title: const Text('仅允许远端观看屏幕 (禁止点击与控制)'),
                  value: _eng.viewOnly,
                  onChanged: (v) => _eng.setFlags(viewOnly: v),
                ),
                SwitchListTile(
                  contentPadding: EdgeInsets.zero,
                  title: const Text('暂停接受新的被控连接'),
                  value: _eng.paused,
                  onChanged: (v) => _eng.setFlags(paused: v),
                ),
              ],
            ),
          ),
        ),
        if (_eng.activities.isNotEmpty) ...[
          const SizedBox(height: 14),
          const Text(
            '安全审计日志',
            style: TextStyle(fontSize: 14, fontWeight: FontWeight.w700),
          ),
          const SizedBox(height: 8),
          Card(
            child: Padding(
              padding: const EdgeInsets.all(12),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  for (final act in _eng.activities.take(8))
                    Padding(
                      padding: const EdgeInsets.symmetric(vertical: 4),
                      child: Text(
                        '• ${act.message}',
                        style: TextStyle(
                          fontSize: 12,
                          color: act.level == 'warn'
                              ? Colors.amberAccent
                              : act.level == 'ok'
                              ? const Color(0xFF34D399)
                              : Colors.white70,
                        ),
                      ),
                    ),
                ],
              ),
            ),
          ),
        ],
      ],
    );
  }

  Future<void> _promptCreateInboxText() async {
    final fnCtrl = TextEditingController(text: 'memo.txt');
    final bodyCtrl = TextEditingController();
    try {
      await showDialog<void>(
        context: context,
        builder: (ctx) => AlertDialog(
          title: const Text('新建收发箱文本文件'),
          content: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              TextField(
                controller: fnCtrl,
                decoration: const InputDecoration(labelText: '文件名'),
              ),
              const SizedBox(height: 8),
              TextField(
                controller: bodyCtrl,
                maxLines: 4,
                decoration: const InputDecoration(labelText: '内容'),
              ),
            ],
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.of(ctx).pop(),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () async {
                final rawName = fnCtrl.text.trim();
                final safeLeaf = rawName
                    .replaceAll(RegExp(r'[\\/]+'), '_')
                    .replaceAll('..', '_')
                    .trim();
                final finalLeaf =
                    (safeLeaf.isEmpty || safeLeaf.startsWith('.pulsedesk-up-'))
                    ? 'memo.txt'
                    : safeLeaf;
                final jail = SandboxedFileJail(_eng.sharedFilesDir);
                final safeTarget = jail.resolveSafe(finalLeaf);
                await File(safeTarget).writeAsString(bodyCtrl.text);
                if (ctx.mounted) Navigator.of(ctx).pop();
                await _eng.refreshInboxEntries();
              },
              child: const Text('保存'),
            ),
          ],
        ),
      );
    } finally {
      fnCtrl.dispose();
      bodyCtrl.dispose();
    }
  }

  Widget _buildInboxTab() {
    final files = _eng.inboxEntries;

    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    const Icon(
                      Icons.inventory_2_outlined,
                      color: Color(0xFF14B8A6),
                    ),
                    const SizedBox(width: 8),
                    const Expanded(
                      child: Text(
                        '本机 E2EE 安全文件收发箱',
                        style: TextStyle(
                          fontSize: 16,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                    ),
                    IconButton(
                      tooltip: '刷新收发箱',
                      onPressed: () => unawaited(_eng.refreshInboxEntries()),
                      icon: const Icon(Icons.refresh, size: 20),
                    ),
                    TextButton.icon(
                      onPressed: _promptCreateInboxText,
                      icon: const Icon(Icons.note_add_outlined, size: 18),
                      label: const Text('新建文本'),
                    ),
                  ],
                ),
                const SizedBox(height: 4),
                Text(
                  '远端主控上传到本手机的文件、以及您从远端电脑下载的文件均安全保存在此沙盒目录：\n${_eng.sharedFilesDir}',
                  style: const TextStyle(fontSize: 12, color: Colors.white60),
                ),
              ],
            ),
          ),
        ),
        const SizedBox(height: 12),
        if (files.isEmpty)
          const Card(
            child: Padding(
              padding: EdgeInsets.all(24),
              child: Center(child: Text('收发箱暂无文件')),
            ),
          )
        else
          for (final item in files)
            Card(
              margin: const EdgeInsets.only(bottom: 8),
              child: ListTile(
                leading: Icon(
                  item.isDir ? Icons.folder : Icons.insert_drive_file_outlined,
                  color: const Color(0xFF14B8A6),
                ),
                title: Text(item.name),
                subtitle: Text(
                  item.isDir
                      ? '文件夹'
                      : '${(item.sizeBytes / 1024).toStringAsFixed(1)} KB',
                ),
                onTap: !item.isDir
                    ? () async {
                        if (item.sizeBytes > 256 * 1024) {
                          _toast('文件较大 (${(item.sizeBytes / 1024).toStringAsFixed(0)} KB)，请通过远程文件管理收发');
                          return;
                        }
                        try {
                          final txt = await File(item.path).readAsString();
                          if (!mounted) return;
                          await showDialog<void>(
                            context: context,
                            builder: (ctx) => AlertDialog(
                              title: Text(item.name),
                              content: SingleChildScrollView(
                                child: SelectableText(txt),
                              ),
                              actions: [
                                TextButton(
                                  onPressed: () {
                                    Clipboard.setData(ClipboardData(text: txt));
                                    Navigator.of(ctx).pop();
                                    _toast('已复制文件内容');
                                  },
                                  child: const Text('复制内容'),
                                ),
                                FilledButton(
                                  onPressed: () => Navigator.of(ctx).pop(),
                                  child: const Text('关闭'),
                                ),
                              ],
                            ),
                          );
                        } catch (_) {
                          _toast('二进制文件已就绪，可通过远程文件管理收发');
                        }
                      }
                    : null,
                trailing: IconButton(
                  icon: const Icon(
                    Icons.delete_outline,
                    color: Colors.redAccent,
                  ),
                  onPressed: () async {
                    try {
                      if (item.isDir) {
                        await Directory(item.path).delete(recursive: true);
                      } else {
                        await File(item.path).delete();
                      }
                    } catch (_) {}
                    await _eng.refreshInboxEntries();
                  },
                ),
              ),
            ),
      ],
    );
  }

  Widget _buildRoutingTab() {
    final cfg = _eng.configStore.config;
    final dec = _eng.decision;

    return ListView(
      padding: const EdgeInsets.all(16),
      children: [
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Icon(
                      Icons.circle,
                      size: 12,
                      color: _eng.serverConnected
                          ? const Color(0xFF10B981)
                          : Colors.amber,
                    ),
                    const SizedBox(width: 8),
                    Expanded(
                      child: Text(
                        '当前主节点：${dec.primary.label}',
                        style: const TextStyle(
                          fontSize: 15,
                          fontWeight: FontWeight.w700,
                        ),
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 8),
                Text(
                  dec.reason,
                  style: const TextStyle(fontSize: 12.5, color: Colors.white70),
                ),
                if (_eng.standbyConnected && dec.secondary != null)
                  Padding(
                    padding: const EdgeInsets.only(top: 6),
                    child: Text(
                      '跨区互通待命节点已在线：${dec.secondary!.shortLabel}',
                      style: const TextStyle(
                        fontSize: 12,
                        color: Color(0xFF2DD4BF),
                      ),
                    ),
                  ),
                if (_eng.serverError.isNotEmpty && !_eng.serverConnected)
                  Padding(
                    padding: const EdgeInsets.only(top: 6),
                    child: Text(
                      _eng.serverError,
                      style: const TextStyle(
                        fontSize: 12,
                        color: Colors.amberAccent,
                      ),
                    ),
                  ),
              ],
            ),
          ),
        ),
        const SizedBox(height: 14),
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                const Text(
                  '区域路由策略 (大陆 VPS / 海外 Google 双区架构)',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700),
                ),
                const SizedBox(height: 8),
                for (final opt in const [
                  ('auto', '智能分流 (推荐)', '中国大陆自动走 VPS (1.15.248.178)，海外自动走 Google Cloud 并跨区互通'),
                  ('cn', '固定中国大陆节点', '强制接入大陆专属 VPS 原生 TCP 服务端'),
                  ('global', '固定海外 Google 节点', '强制接入 Google Cloud WSS 全球服务端 (含大陆待命互通)'),
                  ('custom', '自定义私有服务器', '接入您自建的任意 hbbs / hbbr 或 Cloud 节点'),
                ])
                  ListTile(
                    contentPadding: EdgeInsets.zero,
                    leading: Icon(
                      cfg.regionMode == opt.$1
                          ? Icons.radio_button_checked
                          : Icons.radio_button_off,
                      color: cfg.regionMode == opt.$1
                          ? const Color(0xFF14B8A6)
                          : Colors.white54,
                    ),
                    title: Text(opt.$2),
                    subtitle: Text(
                      opt.$3,
                      style: const TextStyle(fontSize: 12),
                    ),
                    onTap: () => unawaited(
                      _eng.updateConfig(cfg.copyWith(regionMode: opt.$1)),
                    ),
                  ),
                const Divider(),
                SwitchListTile(
                  contentPadding: EdgeInsets.zero,
                  title: const Text('强制走加密中继 (跳过局域网直连探测)'),
                  value: cfg.alwaysRelay,
                  onChanged: (v) =>
                      unawaited(_eng.updateConfig(cfg.copyWith(alwaysRelay: v))),
                ),
                if (cfg.regionMode == 'custom') ...[
                  const SizedBox(height: 8),
                  TextField(
                    controller: _customIdCtrl,
                    decoration: const InputDecoration(
                      labelText: '自定义 ID 信令服务器 (IP:21116 或 https://...)',
                      isDense: true,
                    ),
                  ),
                  const SizedBox(height: 10),
                  TextField(
                    controller: _customRelayCtrl,
                    decoration: const InputDecoration(
                      labelText: '自定义 Relay 中继服务器 (可选)',
                      isDense: true,
                    ),
                  ),
                  const SizedBox(height: 10),
                  TextField(
                    controller: _customKeyCtrl,
                    decoration: const InputDecoration(
                      labelText: '服务器 Ed25519 公钥 (Base64，可选)',
                      isDense: true,
                    ),
                  ),
                  const SizedBox(height: 12),
                  FilledButton(
                    onPressed: () async {
                      await _eng.updateConfig(
                        cfg.copyWith(
                          regionMode: 'custom',
                          customIdServer: _customIdCtrl.text.trim(),
                          customRelayServer: _customRelayCtrl.text.trim(),
                          customServerKey: _customKeyCtrl.text.trim(),
                        ),
                      );
                      _toast('已保存自定义服务器并重新连接');
                    },
                    child: const Text('保存并重连'),
                  ),
                ],
              ],
            ),
          ),
        ),
      ],
    );
  }

  @override
  Widget build(BuildContext context) {
    if (!_eng.isInitialized) {
      return const Scaffold(
        body: Center(
          child: CircularProgressIndicator(color: Color(0xFF14B8A6)),
        ),
      );
    }

    return Scaffold(
      appBar: AppBar(
        backgroundColor: const Color(0xFF101720),
        title: Row(
          children: [
            Container(
              width: 28,
              height: 28,
              decoration: BoxDecoration(
                borderRadius: BorderRadius.circular(8),
                gradient: const LinearGradient(
                  colors: [Color(0xFF14B8A6), Color(0xFF0F766E)],
                ),
              ),
              child: const Icon(
                Icons.important_devices,
                size: 16,
                color: Colors.white,
              ),
            ),
            const SizedBox(width: 10),
            const Text(
              'PulseDesk',
              style: TextStyle(fontWeight: FontWeight.w800, fontSize: 18),
            ),
            const SizedBox(width: 6),
            Text(
              'v$appVersion',
              style: const TextStyle(fontSize: 11, color: Colors.white54),
            ),
          ],
        ),
        actions: [
          Padding(
            padding: const EdgeInsets.only(right: 12),
            child: Chip(
              visualDensity: VisualDensity.compact,
              avatar: Icon(
                Icons.circle,
                size: 10,
                color: _eng.serverConnected
                    ? const Color(0xFF10B981)
                    : Colors.amber,
              ),
              label: Text(
                _eng.decision.primary.shortLabel,
                style: const TextStyle(fontSize: 11.5),
              ),
            ),
          ),
        ],
      ),
      body: IndexedStack(
        index: _tabIndex,
        children: [
          _buildControllerTab(),
          _buildHostTab(),
          _buildInboxTab(),
          _buildRoutingTab(),
        ],
      ),
      bottomNavigationBar: NavigationBar(
        backgroundColor: const Color(0xFF101720),
        selectedIndex: _tabIndex,
        onDestinationSelected: (idx) => setState(() => _tabIndex = idx),
        destinations: [
          const NavigationDestination(
            icon: Icon(Icons.cast_connected_outlined),
            selectedIcon: Icon(Icons.cast_connected),
            label: '远程控制',
          ),
          NavigationDestination(
            icon: Badge(
              isLabelVisible: _eng.activeSessions.isNotEmpty,
              label: Text('${_eng.activeSessions.length}'),
              child: const Icon(Icons.phone_android_outlined),
            ),
            selectedIcon: Badge(
              isLabelVisible: _eng.activeSessions.isNotEmpty,
              label: Text('${_eng.activeSessions.length}'),
              child: const Icon(Icons.phone_android),
            ),
            label: '本机被控',
          ),
          const NavigationDestination(
            icon: Icon(Icons.folder_copy_outlined),
            selectedIcon: Icon(Icons.folder_copy),
            label: '文件收发箱',
          ),
          const NavigationDestination(
            icon: Icon(Icons.public_outlined),
            selectedIcon: Icon(Icons.public),
            label: '节点分流',
          ),
        ],
      ),
    );
  }
}
