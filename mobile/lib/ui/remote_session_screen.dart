import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../core/controller_session.dart';
import '../core/wire_stream.dart';

class RemoteSessionScreen extends StatefulWidget {
  final MobileControllerSession session;
  final String localSharedFilesDir;

  const RemoteSessionScreen({
    super.key,
    required this.session,
    required this.localSharedFilesDir,
  });

  @override
  State<RemoteSessionScreen> createState() => _RemoteSessionScreenState();
}

class _RemoteSessionScreenState extends State<RemoteSessionScreen> {
  bool _trackpadMode = false;
  bool _zoomPanMode = false;
  double _cursorNx = 0.5;
  double _cursorNy = 0.5;
  double _lastPanNx = 0.5;
  double _lastPanNy = 0.5;
  int _lastMoveSentMs = 0;
  int _lastTapAtMs = 0;
  Offset _lastTapLocalPos = Offset.zero;
  String _qualityPreset = 'balanced'; // smooth | balanced | hd
  bool _poppedOnClose = false;

  MobileControllerSession get _sess => widget.session;

  @override
  void initState() {
    super.initState();
    _sess.addListener(_onSessionChanged);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      if (_sess.mode == 'files') {
        _openFileManagerSheet();
      } else if (_sess.mode == 'terminal') {
        _openTerminalSheet();
      }
    });
  }

  @override
  void dispose() {
    _sess.removeListener(_onSessionChanged);
    unawaited(_sess.close(reason: '已退出远程控制界面', notifyPeer: true));
    super.dispose();
  }

  void _onSessionChanged() {
    if (!mounted) return;
    if (_sess.isClosed && !_poppedOnClose) {
      _poppedOnClose = true;
      final msg = _sess.closedReason;
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(content: Text(msg.isNotEmpty ? msg : '远程会话已结束')),
      );
      Navigator.of(context).maybePop();
      return;
    }
    setState(() {});
  }

  ({double left, double top, double drawnW, double drawnH}) _drawnRect(
    Size boxSize,
  ) {
    final rw = _sess.remoteWidth.clamp(1, 16384).toDouble();
    final rh = _sess.remoteHeight.clamp(1, 16384).toDouble();
    final scale = (boxSize.width / rw < boxSize.height / rh)
        ? (boxSize.width / rw)
        : (boxSize.height / rh);
    final drawnW = (rw * scale).clamp(1.0, 16384.0);
    final drawnH = (rh * scale).clamp(1.0, 16384.0);
    final left = (boxSize.width - drawnW) * 0.5;
    final top = (boxSize.height - drawnH) * 0.5;
    return (left: left, top: top, drawnW: drawnW, drawnH: drawnH);
  }

  ({double nx, double ny, bool inside}) _localToNormalized(
    Offset localPos,
    Size boxSize,
  ) {
    final r = _drawnRect(boxSize);
    final inside =
        localPos.dx >= r.left &&
        localPos.dx <= r.left + r.drawnW &&
        localPos.dy >= r.top &&
        localPos.dy <= r.top + r.drawnH;
    final nx = ((localPos.dx - r.left) / r.drawnW).clamp(0.0, 1.0);
    final ny = ((localPos.dy - r.top) / r.drawnH).clamp(0.0, 1.0);
    return (nx: nx, ny: ny, inside: inside);
  }

  Offset _normalizedToLocal(double nx, double ny, Size boxSize) {
    final r = _drawnRect(boxSize);
    return Offset(r.left + nx * r.drawnW, r.top + ny * r.drawnH);
  }

  Future<void> _applyQualityPreset(String preset) async {
    setState(() => _qualityPreset = preset);
    switch (preset) {
      case 'smooth':
        await _sess.setStreamConfig(fps: 15, quality: 45);
        break;
      case 'hd':
        await _sess.setStreamConfig(fps: 12, quality: 84);
        break;
      default:
        await _sess.setStreamConfig(fps: 12, quality: 66);
        break;
    }
  }

  void _openKeyboardSheet() {
    final textCtrl = TextEditingController();
    final clipCtrl = TextEditingController();
    showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      backgroundColor: const Color(0xFF151D27),
      builder: (ctx) {
        return Padding(
          padding: EdgeInsets.only(
            left: 16,
            right: 16,
            top: 16,
            bottom: MediaQuery.of(ctx).viewInsets.bottom + 20,
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              const Text(
                '远程键盘与剪贴板输入',
                style: TextStyle(fontSize: 16, fontWeight: FontWeight.w700),
              ),
              const SizedBox(height: 12),
              Row(
                children: [
                  Expanded(
                    child: TextField(
                      controller: textCtrl,
                      autofocus: true,
                      decoration: const InputDecoration(
                        hintText: '输入中英文文字发送到远端焦点...',
                        isDense: true,
                      ),
                      onSubmitted: (val) {
                        if (val.isNotEmpty) {
                          unawaited(_sess.sendText(val));
                          textCtrl.clear();
                        }
                      },
                    ),
                  ),
                  const SizedBox(width: 8),
                  FilledButton(
                    onPressed: () {
                      final txt = textCtrl.text;
                      if (txt.isNotEmpty) {
                        unawaited(_sess.sendText(txt));
                        textCtrl.clear();
                      }
                    },
                    child: const Text('发送文字'),
                  ),
                ],
              ),
              const SizedBox(height: 12),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                children: [
                  for (final k in const [
                    ('Enter', '回车'),
                    ('Backspace', '退格'),
                    ('Tab', 'Tab'),
                    ('Escape', 'Esc'),
                    (' ', '空格'),
                    ('ArrowUp', '↑'),
                    ('ArrowDown', '↓'),
                    ('ArrowLeft', '←'),
                    ('ArrowRight', '→'),
                  ])
                    OutlinedButton(
                      onPressed: () => unawaited(_sess.sendKey(key: k.$1)),
                      child: Text(k.$2),
                    ),
                ],
              ),
              const Divider(height: 24),
              Row(
                children: [
                  Expanded(
                    child: TextField(
                      controller: clipCtrl,
                      decoration: const InputDecoration(
                        hintText: '同步文本到远端剪贴板...',
                        isDense: true,
                      ),
                    ),
                  ),
                  const SizedBox(width: 8),
                  OutlinedButton(
                    onPressed: () {
                      final txt = clipCtrl.text;
                      if (txt.isNotEmpty) {
                        unawaited(_sess.sendClipboard(txt));
                        Navigator.of(ctx).pop();
                        ScaffoldMessenger.of(context).showSnackBar(
                          const SnackBar(content: Text('已加密推送到远端剪贴板')),
                        );
                      }
                    },
                    child: const Text('推送剪贴板'),
                  ),
                ],
              ),
            ],
          ),
        );
      },
    ).whenComplete(() {
      textCtrl.dispose();
      clipCtrl.dispose();
    });
  }

  void _openShortcutsSheet() {
    showModalBottomSheet<void>(
      context: context,
      backgroundColor: const Color(0xFF151D27),
      builder: (ctx) {
        Widget actionChip(IconData icon, String label, String action) {
          return ActionChip(
            avatar: Icon(icon, size: 18, color: const Color(0xFF14B8A6)),
            label: Text(label),
            onPressed: () {
              unawaited(_sess.sendShortcut(action));
              Navigator.of(ctx).pop();
            },
          );
        }

        return SafeArea(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                const Text(
                  '安卓被控系统导航',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700),
                ),
                const SizedBox(height: 10),
                Wrap(
                  spacing: 8,
                  runSpacing: 8,
                  children: [
                    actionChip(Icons.arrow_back, '安卓返回', 'android_back'),
                    actionChip(Icons.home_outlined, '安卓主页', 'android_home'),
                    actionChip(Icons.layers_outlined, '最近任务', 'android_recents'),
                    actionChip(
                      Icons.notifications_none,
                      '下拉通知栏',
                      'android_notifications',
                    ),
                    actionChip(Icons.lock_outline, '锁屏', 'lock_screen'),
                  ],
                ),
                const SizedBox(height: 18),
                const Text(
                  '电脑被控系统快捷键',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700),
                ),
                const SizedBox(height: 10),
                Wrap(
                  spacing: 8,
                  runSpacing: 8,
                  children: [
                    actionChip(Icons.desktop_windows_outlined, '显示桌面 (Win+D)', 'win_d'),
                    actionChip(Icons.swap_horiz, '切换窗口 (Alt+Tab)', 'alt_tab'),
                    actionChip(Icons.analytics_outlined, '任务管理器', 'task_mgr'),
                    actionChip(Icons.security, 'Ctrl+Alt+Del', 'ctrl_alt_del'),
                    actionChip(Icons.copy, '复制 (Ctrl+C)', 'ctrl_c'),
                    actionChip(Icons.paste, '粘贴 (Ctrl+V)', 'ctrl_v'),
                  ],
                ),
              ],
            ),
          ),
        );
      },
    );
  }

  void _openFileManagerSheet() {
    showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      backgroundColor: const Color(0xFF151D27),
      builder: (ctx) => _RemoteFileManagerSheet(
        session: _sess,
        localSharedFilesDir: widget.localSharedFilesDir,
      ),
    ).whenComplete(() {
      if (!_sess.isClosed) {
        unawaited(_sess.requestKeyframe());
      }
    });
  }

  void _openTerminalSheet() {
    showModalBottomSheet<void>(
      context: context,
      isScrollControlled: true,
      backgroundColor: const Color(0xFF0E141B),
      builder: (ctx) => _RemoteTerminalSheet(session: _sess),
    ).whenComplete(() {
      if (!_sess.isClosed) {
        unawaited(_sess.requestKeyframe());
      }
    });
  }

  Widget _buildViewport() {
    final imgBytes = _sess.latestImageBytes;
    if (imgBytes == null || imgBytes.isEmpty) {
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              const CircularProgressIndicator(color: Color(0xFF14B8A6)),
              const SizedBox(height: 16),
              Text(
                _sess.desktopStatusError.isNotEmpty
                    ? _sess.desktopStatusError
                    : 'E2EE 加密通道已建立，正在等待远端首帧画面...',
                textAlign: TextAlign.center,
                style: const TextStyle(color: Colors.white70, fontSize: 14),
              ),
              const SizedBox(height: 12),
              OutlinedButton.icon(
                onPressed: () => unawaited(_sess.requestKeyframe()),
                icon: const Icon(Icons.refresh, size: 18),
                label: const Text('请求刷新画面'),
              ),
            ],
          ),
        ),
      );
    }

    final remoteImage = Image.memory(
      imgBytes,
      gaplessPlayback: true,
      fit: BoxFit.contain,
      width: double.infinity,
      height: double.infinity,
    );

    if (_zoomPanMode) {
      return InteractiveViewer(
        minScale: 1.0,
        maxScale: 5.0,
        child: remoteImage,
      );
    }

    return LayoutBuilder(
      builder: (ctx, constraints) {
        final boxSize = Size(constraints.maxWidth, constraints.maxHeight);
        final rect = _drawnRect(boxSize);

        if (_trackpadMode) {
          final cursorOffset = _normalizedToLocal(_cursorNx, _cursorNy, boxSize);
          return Stack(
            fit: StackFit.expand,
            children: [
              GestureDetector(
                behavior: HitTestBehavior.opaque,
                onPanUpdate: (details) {
                  final dx = details.delta.dx / rect.drawnW.clamp(120.0, 4096.0);
                  final dy = details.delta.dy / rect.drawnH.clamp(120.0, 4096.0);
                  setState(() {
                    _cursorNx = (_cursorNx + dx * 1.35).clamp(0.0, 1.0);
                    _cursorNy = (_cursorNy + dy * 1.35).clamp(0.0, 1.0);
                  });
                  final nowMs = DateTime.now().millisecondsSinceEpoch;
                  if (nowMs - _lastMoveSentMs >= 18) {
                    _lastMoveSentMs = nowMs;
                    unawaited(
                      _sess.sendMouse(op: 'move', nx: _cursorNx, ny: _cursorNy),
                    );
                  }
                },
                onTapUp: (details) {
                  final nowMs = DateTime.now().millisecondsSinceEpoch;
                  final isDouble =
                      (nowMs - _lastTapAtMs <= 260) &&
                      (details.localPosition - _lastTapLocalPos).distance <=
                          18.0;
                  _lastTapAtMs = isDouble ? 0 : nowMs;
                  _lastTapLocalPos = details.localPosition;
                  unawaited(
                    _sess.sendMouse(
                      op: isDouble ? 'dblclick' : 'click',
                      nx: _cursorNx,
                      ny: _cursorNy,
                      button: 'left',
                    ),
                  );
                },
                onLongPress: () {
                  HapticFeedback.mediumImpact();
                  unawaited(
                    _sess.sendMouse(
                      op: 'click',
                      nx: _cursorNx,
                      ny: _cursorNy,
                      button: 'right',
                    ),
                  );
                },
                child: remoteImage,
              ),
              Positioned(
                left: cursorOffset.dx - 11,
                top: cursorOffset.dy - 11,
                child: IgnorePointer(
                  child: Container(
                    width: 22,
                    height: 22,
                    decoration: BoxDecoration(
                      shape: BoxShape.circle,
                      color: const Color(0x5514B8A6),
                      border: Border.all(
                        color: const Color(0xFF2DD4BF),
                        width: 2,
                      ),
                    ),
                    child: const Center(
                      child: Icon(
                        Icons.navigation,
                        size: 12,
                        color: Colors.white,
                      ),
                    ),
                  ),
                ),
              ),
              Positioned(
                left: 8,
                right: 8,
                bottom: 10,
                child: Wrap(
                  alignment: WrapAlignment.center,
                  spacing: 6,
                  runSpacing: 6,
                  children: [
                    _FloatingPadButton(
                      label: '左键',
                      onTap: () => unawaited(
                        _sess.sendMouse(
                          op: 'click',
                          nx: _cursorNx,
                          ny: _cursorNy,
                          button: 'left',
                        ),
                      ),
                    ),
                    _FloatingPadButton(
                      label: '双击',
                      onTap: () => unawaited(
                        _sess.sendMouse(
                          op: 'dblclick',
                          nx: _cursorNx,
                          ny: _cursorNy,
                          button: 'left',
                        ),
                      ),
                    ),
                    _FloatingPadButton(
                      label: '右键',
                      onTap: () => unawaited(
                        _sess.sendMouse(
                          op: 'click',
                          nx: _cursorNx,
                          ny: _cursorNy,
                          button: 'right',
                        ),
                      ),
                    ),
                    _FloatingPadButton(
                      label: '上滚',
                      onTap: () => unawaited(
                        _sess.sendMouse(
                          op: 'wheel',
                          nx: _cursorNx,
                          ny: _cursorNy,
                          deltaY: -120,
                        ),
                      ),
                    ),
                    _FloatingPadButton(
                      label: '下滚',
                      onTap: () => unawaited(
                        _sess.sendMouse(
                          op: 'wheel',
                          nx: _cursorNx,
                          ny: _cursorNy,
                          deltaY: 120,
                        ),
                      ),
                    ),
                  ],
                ),
              ),
            ],
          );
        }

        // Direct touch mode (0ms single-tap latency, tight double-tap, long-press right-click, accurate drag/swipe)
        return GestureDetector(
          behavior: HitTestBehavior.opaque,
          onTapUp: (details) {
            final pt = _localToNormalized(details.localPosition, boxSize);
            if (!pt.inside) return;
            final nowMs = DateTime.now().millisecondsSinceEpoch;
            final isDouble =
                (nowMs - _lastTapAtMs <= 260) &&
                (details.localPosition - _lastTapLocalPos).distance <= 18.0;
            _lastTapAtMs = isDouble ? 0 : nowMs;
            _lastTapLocalPos = details.localPosition;
            unawaited(
              _sess.sendMouse(
                op: isDouble ? 'dblclick' : 'click',
                nx: pt.nx,
                ny: pt.ny,
                button: 'left',
              ),
            );
          },
          onLongPressStart: (details) {
            final pt = _localToNormalized(details.localPosition, boxSize);
            if (!pt.inside) return;
            HapticFeedback.mediumImpact();
            unawaited(
              _sess.sendMouse(
                op: 'click',
                nx: pt.nx,
                ny: pt.ny,
                button: 'right',
              ),
            );
          },
          onPanStart: (details) {
            final pt = _localToNormalized(details.localPosition, boxSize);
            _lastPanNx = pt.nx;
            _lastPanNy = pt.ny;
            _lastMoveSentMs = DateTime.now().millisecondsSinceEpoch;
            unawaited(
              _sess.sendMouse(op: 'down', nx: pt.nx, ny: pt.ny, button: 'left'),
            );
          },
          onPanUpdate: (details) {
            final pt = _localToNormalized(details.localPosition, boxSize);
            _lastPanNx = pt.nx;
            _lastPanNy = pt.ny;
            final nowMs = DateTime.now().millisecondsSinceEpoch;
            if (nowMs - _lastMoveSentMs >= 20) {
              _lastMoveSentMs = nowMs;
              unawaited(
                _sess.sendMouse(
                  op: 'move',
                  nx: pt.nx,
                  ny: pt.ny,
                  button: 'left',
                ),
              );
            }
          },
          onPanEnd: (_) {
            unawaited(
              _sess.sendMouse(
                op: 'up',
                nx: _lastPanNx,
                ny: _lastPanNy,
                button: 'left',
              ),
            );
          },
          onPanCancel: () {
            unawaited(
              _sess.sendMouse(
                op: 'up',
                nx: _lastPanNx,
                ny: _lastPanNy,
                button: 'left',
              ),
            );
          },
          child: remoteImage,
        );
      },
    );
  }

  @override
  Widget build(BuildContext context) {
    final fpsText = _sess.currentFps > 0
        ? '${_sess.currentFps.toStringAsFixed(1)} FPS'
        : '-- FPS';
    final rttText = _sess.latencyMs > 0 ? '${_sess.latencyMs}ms' : '--ms';
    final nodeLabel = _sess.viaNode.toUpperCase();

    return Scaffold(
      backgroundColor: const Color(0xFF070A0E),
      appBar: AppBar(
        backgroundColor: const Color(0xFF101720),
        leading: IconButton(
          tooltip: '断开连接',
          icon: const Icon(Icons.close),
          onPressed: () async {
            _poppedOnClose = true;
            await _sess.close();
            if (context.mounted) Navigator.of(context).maybePop();
          },
        ),
        titleSpacing: 0,
        title: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                const Icon(Icons.lock, size: 14, color: Color(0xFF14B8A6)),
                const SizedBox(width: 5),
                Flexible(
                  child: Text(
                    '${_sess.remoteHostname} (${formatId(_sess.targetId)})',
                    overflow: TextOverflow.ellipsis,
                    style: const TextStyle(
                      fontSize: 14,
                      fontWeight: FontWeight.w700,
                    ),
                  ),
                ),
              ],
            ),
            Text(
              'E2EE · ${_sess.transport.toUpperCase()} ($nodeLabel) · $fpsText · $rttText',
              style: const TextStyle(fontSize: 11, color: Colors.white60),
            ),
          ],
        ),
        actions: [
          PopupMenuButton<String>(
            tooltip: '画质调节',
            icon: const Icon(Icons.tune, size: 20),
            initialValue: _qualityPreset,
            onSelected: _applyQualityPreset,
            itemBuilder: (_) => const [
              PopupMenuItem(value: 'smooth', child: Text('流畅优先 (省流 15FPS)')),
              PopupMenuItem(value: 'balanced', child: Text('均衡画质 (默认)')),
              PopupMenuItem(value: 'hd', child: Text('高清原画 (84% JPEG)')),
            ],
          ),
        ],
      ),
      body: Column(
        children: [
          if (_sess.remoteOs == 'android')
            Container(
              color: const Color(0xFF111A24),
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 4),
              child: Row(
                mainAxisAlignment: MainAxisAlignment.spaceEvenly,
                children: [
                  TextButton.icon(
                    onPressed: () => unawaited(_sess.sendShortcut('android_back')),
                    icon: const Icon(Icons.arrow_back, size: 16),
                    label: const Text('返回'),
                  ),
                  TextButton.icon(
                    onPressed: () => unawaited(_sess.sendShortcut('android_home')),
                    icon: const Icon(Icons.circle_outlined, size: 16),
                    label: const Text('主页'),
                  ),
                  TextButton.icon(
                    onPressed: () =>
                        unawaited(_sess.sendShortcut('android_recents')),
                    icon: const Icon(Icons.crop_square, size: 16),
                    label: const Text('任务'),
                  ),
                ],
              ),
            ),
          Expanded(child: _buildViewport()),
          SafeArea(
            top: false,
            child: Container(
              color: const Color(0xFF101720),
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 6),
              child: Row(
                mainAxisAlignment: MainAxisAlignment.spaceAround,
                children: [
                  _BottomToolBtn(
                    icon: _trackpadMode ? Icons.mouse : Icons.touch_app,
                    label: _trackpadMode ? '触控板' : '触屏直点',
                    active: _trackpadMode,
                    onTap: () => setState(() {
                      _trackpadMode = !_trackpadMode;
                      if (_trackpadMode) _zoomPanMode = false;
                    }),
                  ),
                  _BottomToolBtn(
                    icon: Icons.zoom_in,
                    label: _zoomPanMode ? '双指缩放中' : '缩放浏览',
                    active: _zoomPanMode,
                    onTap: () => setState(() {
                      _zoomPanMode = !_zoomPanMode;
                      if (_zoomPanMode) _trackpadMode = false;
                    }),
                  ),
                  _BottomToolBtn(
                    icon: Icons.keyboard_alt_outlined,
                    label: '键盘',
                    onTap: _openKeyboardSheet,
                  ),
                  _BottomToolBtn(
                    icon: Icons.bolt,
                    label: '快捷键',
                    onTap: _openShortcutsSheet,
                  ),
                  _BottomToolBtn(
                    icon: Icons.folder_open,
                    label: '文件',
                    onTap: _openFileManagerSheet,
                  ),
                  _BottomToolBtn(
                    icon: Icons.terminal,
                    label: '终端',
                    onTap: _openTerminalSheet,
                  ),
                ],
              ),
            ),
          ),
        ],
      ),
    );
  }
}

class _FloatingPadButton extends StatelessWidget {
  final String label;
  final VoidCallback onTap;

  const _FloatingPadButton({required this.label, required this.onTap});

  @override
  Widget build(BuildContext context) {
    return Material(
      color: const Color(0xCC151D27),
      borderRadius: BorderRadius.circular(20),
      child: InkWell(
        borderRadius: BorderRadius.circular(20),
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
          child: Text(
            label,
            style: const TextStyle(fontSize: 12, fontWeight: FontWeight.w600),
          ),
        ),
      ),
    );
  }
}

class _BottomToolBtn extends StatelessWidget {
  final IconData icon;
  final String label;
  final bool active;
  final VoidCallback onTap;

  const _BottomToolBtn({
    required this.icon,
    required this.label,
    this.active = false,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final color = active ? const Color(0xFF14B8A6) : Colors.white70;
    return InkWell(
      borderRadius: BorderRadius.circular(10),
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 6),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Icon(icon, size: 20, color: color),
            const SizedBox(height: 2),
            Text(label, style: TextStyle(fontSize: 11, color: color)),
          ],
        ),
      ),
    );
  }
}

class _RemoteFileManagerSheet extends StatefulWidget {
  final MobileControllerSession session;
  final String localSharedFilesDir;

  const _RemoteFileManagerSheet({
    required this.session,
    required this.localSharedFilesDir,
  });

  @override
  State<_RemoteFileManagerSheet> createState() =>
      _RemoteFileManagerSheetState();
}

class _RemoteFileManagerSheetState extends State<_RemoteFileManagerSheet> {
  String _currentPath = '/';
  List<RemoteFileEntry> _entries = const [];
  bool _loading = true;
  String _status = '';

  @override
  void initState() {
    super.initState();
    unawaited(_loadPath('/'));
  }

  Future<void> _loadPath(String path) async {
    setState(() {
      _loading = true;
      _status = '';
    });
    try {
      final res = await widget.session.listFiles(path);
      if (!mounted) return;
      setState(() {
        _currentPath = res.path;
        _entries = res.entries;
        _loading = false;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _loading = false;
        _status = '读取失败: $e';
      });
    }
  }

  String _parentPath(String p) {
    if (p.isEmpty || p == '/') return '/';
    final clean = p.endsWith('/') ? p.substring(0, p.length - 1) : p;
    final idx = clean.lastIndexOf('/');
    return idx <= 0 ? '/' : clean.substring(0, idx);
  }

  Future<void> _uploadFromLocalInbox() async {
    final dir = Directory(widget.localSharedFilesDir);
    if (!await dir.exists()) {
      await dir.create(recursive: true);
    }
    final localFiles = <File>[];
    await for (final entity in dir.list(followLinks: false)) {
      if (entity is File) {
        final name = entity.uri.pathSegments.where((s) => s.isNotEmpty).last;
        if (!name.startsWith('.pulsedesk-up-')) {
          localFiles.add(entity);
        }
      }
    }
    if (!mounted) return;

    final nameCtrl = TextEditingController(text: 'mobile-note.txt');
    final contentCtrl = TextEditingController();
    try {
      await showDialog<void>(
        context: context,
        builder: (ctx) {
          return AlertDialog(
            title: const Text('上传文件到远端目录'),
            content: SingleChildScrollView(
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  if (localFiles.isNotEmpty) ...[
                    const Text(
                      '从本机文件收发箱选择上传：',
                      style: TextStyle(fontSize: 13, color: Colors.white70),
                    ),
                    const SizedBox(height: 8),
                    for (final f in localFiles.take(8))
                      ListTile(
                        dense: true,
                        contentPadding: EdgeInsets.zero,
                        leading: const Icon(Icons.insert_drive_file_outlined),
                        title: Text(
                          f.uri.pathSegments.where((s) => s.isNotEmpty).last,
                        ),
                        trailing: const Text('上传'),
                        onTap: () async {
                          Navigator.of(ctx).pop();
                          final name = f.uri.pathSegments
                              .where((s) => s.isNotEmpty)
                              .last;
                          setState(() => _status = '正在加密上传 $name ...');
                          try {
                            final bytes = await f.readAsBytes();
                            await widget.session.uploadFileBytes(
                              remoteDir: _currentPath,
                              fileName: name,
                              bytes: bytes,
                            );
                            await _loadPath(_currentPath);
                            if (mounted) {
                              setState(
                                () => _status = '已上传 $name (SHA-256 校验通过)',
                              );
                            }
                          } catch (e) {
                            if (mounted) setState(() => _status = '上传失败: $e');
                          }
                        },
                      ),
                    const Divider(),
                  ],
                  const Text(
                    '或新建文本文件直接上传：',
                    style: TextStyle(fontSize: 13, color: Colors.white70),
                  ),
                  const SizedBox(height: 8),
                  TextField(
                    controller: nameCtrl,
                    decoration: const InputDecoration(
                      labelText: '文件名',
                      isDense: true,
                    ),
                  ),
                  const SizedBox(height: 8),
                  TextField(
                    controller: contentCtrl,
                    maxLines: 3,
                    decoration: const InputDecoration(
                      labelText: '文件内容',
                      isDense: true,
                    ),
                  ),
                ],
              ),
            ),
            actions: [
              TextButton(
                onPressed: () => Navigator.of(ctx).pop(),
                child: const Text('取消'),
              ),
              FilledButton(
                onPressed: () async {
                  final rawFn = nameCtrl.text.trim();
                  final fn = rawFn.isEmpty
                      ? 'note.txt'
                      : rawFn.replaceAll(RegExp(r'[\\/]+'), '_');
                  final bytes = Uint8List.fromList(
                    utf8.encode(contentCtrl.text),
                  );
                  Navigator.of(ctx).pop();
                  setState(() => _status = '正在加密上传 $fn ...');
                  try {
                    await widget.session.uploadFileBytes(
                      remoteDir: _currentPath,
                      fileName: fn,
                      bytes: bytes,
                    );
                    await _loadPath(_currentPath);
                    if (mounted) {
                      setState(() => _status = '已上传 $fn (SHA-256 校验通过)');
                    }
                  } catch (e) {
                    if (mounted) setState(() => _status = '上传失败: $e');
                  }
                },
                child: const Text('加密上传'),
              ),
            ],
          );
        },
      );
    } finally {
      nameCtrl.dispose();
      contentCtrl.dispose();
    }
  }

  @override
  Widget build(BuildContext context) {
    return SizedBox(
      height: MediaQuery.of(context).size.height * 0.78,
      child: Padding(
        padding: const EdgeInsets.all(16),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                const Icon(Icons.folder_copy, color: Color(0xFF14B8A6)),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    '远端文件管理 · $_currentPath',
                    overflow: TextOverflow.ellipsis,
                    style: const TextStyle(
                      fontSize: 15,
                      fontWeight: FontWeight.w700,
                    ),
                  ),
                ),
                IconButton(
                  tooltip: '上级目录',
                  onPressed: () => unawaited(_loadPath(_parentPath(_currentPath))),
                  icon: const Icon(Icons.arrow_upward),
                ),
                IconButton(
                  tooltip: '上传文件',
                  onPressed: _uploadFromLocalInbox,
                  icon: const Icon(Icons.upload_file),
                ),
                IconButton(
                  tooltip: '刷新',
                  onPressed: () => unawaited(_loadPath(_currentPath)),
                  icon: const Icon(Icons.refresh),
                ),
              ],
            ),
            if (_status.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(bottom: 8),
                child: Text(
                  _status,
                  style: const TextStyle(
                    fontSize: 12,
                    color: Color(0xFF2DD4BF),
                  ),
                ),
              ),
            Expanded(
              child: _loading
                  ? const Center(child: CircularProgressIndicator())
                  : _entries.isEmpty
                  ? const Center(
                      child: Text(
                        '当前远端目录为空',
                        style: TextStyle(color: Colors.white54),
                      ),
                    )
                  : ListView.separated(
                      itemCount: _entries.length,
                      separatorBuilder: (_, _) => const Divider(height: 1),
                      itemBuilder: (ctx, idx) {
                        final item = _entries[idx];
                        return ListTile(
                          leading: Icon(
                            item.isDir
                                ? Icons.folder
                                : Icons.insert_drive_file_outlined,
                            color: item.isDir
                                ? const Color(0xFFF59E0B)
                                : Colors.white70,
                          ),
                          title: Text(item.name),
                          subtitle: Text(
                            item.isDir
                                ? '文件夹'
                                : '${(item.size / 1024).toStringAsFixed(1)} KB',
                            style: const TextStyle(fontSize: 12),
                          ),
                          onTap: item.isDir
                              ? () => unawaited(_loadPath(item.path))
                              : null,
                          trailing: Row(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              if (!item.isDir)
                                IconButton(
                                  tooltip: '下载到本机收发箱',
                                  icon: const Icon(Icons.download),
                                  onPressed: () async {
                                    setState(
                                      () => _status = '正在下载 ${item.name} ...',
                                    );
                                    try {
                                      final saved = await widget.session
                                          .downloadFileToLocalDir(
                                            item.path,
                                            widget.localSharedFilesDir,
                                          );
                                      if (mounted) {
                                        setState(
                                          () => _status =
                                              '已下载至收发箱: ${saved.path.split('/').last}',
                                        );
                                      }
                                    } catch (e) {
                                      if (mounted) {
                                        setState(() => _status = '下载失败: $e');
                                      }
                                    }
                                  },
                                ),
                              IconButton(
                                tooltip: '删除',
                                icon: const Icon(
                                  Icons.delete_outline,
                                  color: Colors.redAccent,
                                ),
                                onPressed: () async {
                                  try {
                                    await widget.session.deleteRemote(item.path);
                                    await _loadPath(_currentPath);
                                  } catch (e) {
                                    if (mounted) {
                                      setState(() => _status = '删除失败: $e');
                                    }
                                  }
                                },
                              ),
                            ],
                          ),
                        );
                      },
                    ),
            ),
          ],
        ),
      ),
    );
  }
}

class _RemoteTerminalSheet extends StatefulWidget {
  final MobileControllerSession session;

  const _RemoteTerminalSheet({required this.session});

  @override
  State<_RemoteTerminalSheet> createState() => _RemoteTerminalSheetState();
}

class _RemoteTerminalSheetState extends State<_RemoteTerminalSheet> {
  final TextEditingController _cmdCtrl = TextEditingController();

  @override
  void initState() {
    super.initState();
    widget.session.addListener(_onUpdate);
    unawaited(widget.session.openTerminal());
  }

  @override
  void dispose() {
    widget.session.removeListener(_onUpdate);
    _cmdCtrl.dispose();
    super.dispose();
  }

  void _onUpdate() {
    if (mounted) setState(() {});
  }

  void _submitCommand() {
    final cmd = _cmdCtrl.text;
    if (cmd.trim().isEmpty) return;
    unawaited(widget.session.sendTerminalInput('$cmd\n'));
    _cmdCtrl.clear();
  }

  @override
  Widget build(BuildContext context) {
    final out = widget.session.terminalOutput;
    return Padding(
      padding: EdgeInsets.only(
        left: 14,
        right: 14,
        top: 14,
        bottom: MediaQuery.of(context).viewInsets.bottom + 14,
      ),
      child: SizedBox(
        height: MediaQuery.of(context).size.height * 0.68,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                const Icon(Icons.terminal, color: Color(0xFF14B8A6)),
                const SizedBox(width: 8),
                const Expanded(
                  child: Text(
                    'E2EE 远程终端',
                    style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700),
                  ),
                ),
                TextButton(
                  onPressed: widget.session.clearTerminalBuffer,
                  child: const Text('清屏'),
                ),
              ],
            ),
            Expanded(
              child: Container(
                padding: const EdgeInsets.all(12),
                decoration: BoxDecoration(
                  color: const Color(0xFF070A0E),
                  borderRadius: BorderRadius.circular(10),
                  border: Border.all(color: Colors.white12),
                ),
                child: SingleChildScrollView(
                  reverse: true,
                  child: SelectableText(
                    out.isEmpty ? '正在打开远端加密终端会话...\n' : out,
                    style: const TextStyle(
                      fontFamily: 'monospace',
                      fontSize: 12.5,
                      color: Color(0xFFA7F3D0),
                    ),
                  ),
                ),
              ),
            ),
            const SizedBox(height: 10),
            Row(
              children: [
                Expanded(
                  child: TextField(
                    controller: _cmdCtrl,
                    style: const TextStyle(fontFamily: 'monospace'),
                    decoration: const InputDecoration(
                      hintText: '输入 Shell / PowerShell 命令...',
                      isDense: true,
                    ),
                    onSubmitted: (_) => _submitCommand(),
                  ),
                ),
                const SizedBox(width: 8),
                FilledButton(
                  onPressed: _submitCommand,
                  child: const Text('执行'),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
