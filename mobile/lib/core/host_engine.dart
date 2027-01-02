import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/foundation.dart';

import 'e2ee_crypto.dart';
import 'geo_router.dart';
import 'native_bridge.dart';
import 'rendezvous_client.dart';
import 'wire_stream.dart';

class HostActivityEntry {
  final int timeMs;
  final String level; // info | ok | warn
  final String message;

  const HostActivityEntry({
    required this.timeMs,
    required this.level,
    required this.message,
  });
}

class ActiveIncomingSessionInfo {
  final String id;
  final String remoteAddr;
  final String transport;
  final String mode;

  const ActiveIncomingSessionInfo({
    required this.id,
    required this.remoteAddr,
    required this.transport,
    required this.mode,
  });
}

class InboxFileEntry {
  final String name;
  final String path;
  final bool isDir;
  final int sizeBytes;

  const InboxFileEntry({
    required this.name,
    required this.path,
    required this.isDir,
    required this.sizeBytes,
  });
}

class _ActiveUploadState {
  final String tmpPath;
  final String targetPath;
  final IOSink sink;
  int total = 0;

  _ActiveUploadState({
    required this.tmpPath,
    required this.targetPath,
    required this.sink,
  });
}

bool _bytesEqual(Uint8List a, Uint8List b) {
  if (identical(a, b)) return true;
  if (a.length != b.length) return false;
  for (var i = 0; i < a.length; i++) {
    if (a[i] != b[i]) return false;
  }
  return true;
}

/// Sandboxed E2EE File Manager restricted to `<storageDir>/shared_files`.
class SandboxedFileJail {
  final String rootPath;
  final VoidCallback? onChanged;
  final Map<String, _ActiveUploadState> _uploads = {};

  SandboxedFileJail(String rawRoot, {this.onChanged})
    : rootPath = Directory(rawRoot).absolute.path;

  Future<void> ensureInitialized() async {
    final dir = Directory(rootPath);
    if (!await dir.exists()) {
      await dir.create(recursive: true);
    }
    final welcome = File('$rootPath/PulseDesk-收发箱说明.txt');
    if (!await welcome.exists()) {
      try {
        await welcome.writeAsString(
          'PulseDesk 移动端 E2EE 安全文件收发箱\n'
          '所有通过远程文件管理器上传或下载的文件均采用端到端 AES-256-GCM 加密与 SHA-256 完整性校验。\n',
        );
      } catch (_) {}
    }
  }

  String resolveSafe(String inputPath) {
    var raw = inputPath.trim();
    if (raw.isEmpty || raw == '/') {
      return rootPath;
    }
    if (raw.contains('\u0000')) {
      throw ArgumentError('路径包含非法字符');
    }
    final rootPrefix = rootPath.endsWith(Platform.pathSeparator)
        ? rootPath
        : '$rootPath${Platform.pathSeparator}';

    String candidate;
    if (raw == rootPath || raw.startsWith(rootPrefix)) {
      candidate = Uri.file(raw).toFilePath();
    } else {
      while (raw.startsWith('/') || raw.startsWith('\\')) {
        raw = raw.substring(1);
      }
      final parts = raw
          .replaceAll('\\', '/')
          .split('/')
          .where((p) => p.isNotEmpty && p != '.')
          .toList();
      final stack = <String>[];
      for (final p in parts) {
        if (p == '..') {
          if (stack.isEmpty) {
            throw ArgumentError('拒绝访问：路径超出移动端安全沙盒目录');
          }
          stack.removeLast();
        } else {
          stack.add(p);
        }
      }
      candidate = stack.isEmpty
          ? rootPath
          : '$rootPath${Platform.pathSeparator}${stack.join(Platform.pathSeparator)}';
    }

    final normalized = File(candidate).absolute.path;
    if (normalized != rootPath && !normalized.startsWith(rootPrefix)) {
      throw ArgumentError('拒绝访问：路径超出移动端安全沙盒目录');
    }
    return normalized;
  }

  String toDisplayPath(String fullPath) {
    if (fullPath == rootPath) return '/';
    final rootPrefix = rootPath.endsWith(Platform.pathSeparator)
        ? rootPath
        : '$rootPath${Platform.pathSeparator}';
    if (fullPath.startsWith(rootPrefix)) {
      final rel = fullPath
          .substring(rootPrefix.length)
          .replaceAll(Platform.pathSeparator, '/');
      return rel.isEmpty ? '/' : '/$rel';
    }
    return '/';
  }

  Future<void> cleanupUploads() async {
    final states = _uploads.values.toList();
    _uploads.clear();
    for (final u in states) {
      try {
        await u.sink.close();
      } catch (_) {}
      try {
        final f = File(u.tmpPath);
        if (await f.exists()) await f.delete();
      } catch (_) {}
    }
  }

  String _sanitizeFsError(Object err) {
    if (err is ArgumentError) {
      return (err.message ?? '请求参数无效').toString();
    }
    if (err is FileSystemException) {
      return err.osError?.message.isNotEmpty == true
          ? '文件操作失败: ${err.osError!.message}'
          : '文件操作失败: ${err.message}';
    }
    return '文件操作失败';
  }

  Future<void> handleMessage(
    Map<String, dynamic> msg,
    Future<void> Function(Map<String, dynamic>) send,
  ) async {
    final type = (msg['type'] ?? '').toString();
    final reqId = (msg['reqId'] ?? '').toString();
    final payload = (msg['payload'] is Map<String, dynamic>)
        ? (msg['payload'] as Map<String, dynamic>)
        : <String, dynamic>{};

    Future<void> sendErr(String errMsg, {String transferId = ''}) {
      return send({
        'type': 'fs.error',
        if (reqId.isNotEmpty) 'reqId': reqId,
        'payload': {
          'message': errMsg,
          if (transferId.isNotEmpty) 'transferId': transferId,
        },
      });
    }

    try {
      switch (type) {
        case 'fs.list':
          final target = resolveSafe((payload['path'] ?? '').toString());
          final dir = Directory(target);
          if (!await dir.exists()) {
            await sendErr('目录不存在');
            return;
          }
          final entries = <Map<String, dynamic>>[];
          await for (final entity in dir.list(followLinks: false)) {
            final name = entity.uri.pathSegments
                .where((s) => s.isNotEmpty)
                .lastOrNull;
            if (name == null || name.startsWith('.pulsedesk-up-')) continue;
            final stat = await entity.stat();
            final isDir = stat.type == FileSystemEntityType.directory;
            entries.add({
              'name': name,
              'path': toDisplayPath(entity.absolute.path),
              'isDir': isDir,
              'size': isDir ? 0 : stat.size,
              'mtimeMs': stat.modified.millisecondsSinceEpoch,
            });
          }
          entries.sort((a, b) {
            final aDir = a['isDir'] == true;
            final bDir = b['isDir'] == true;
            if (aDir != bDir) return aDir ? -1 : 1;
            return a['name']
                .toString()
                .toLowerCase()
                .compareTo(b['name'].toString().toLowerCase());
          });
          await send({
            'type': 'fs.list.res',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {
              'path': toDisplayPath(target),
              'entries': entries,
            },
          });
          break;

        case 'fs.mkdir':
          final target = resolveSafe((payload['path'] ?? '').toString());
          await Directory(target).create(recursive: true);
          onChanged?.call();
          await send({
            'type': 'fs.op.res',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {'ok': true, 'path': toDisplayPath(target)},
          });
          break;

        case 'fs.rename':
          final from = resolveSafe((payload['from'] ?? '').toString());
          final to = resolveSafe((payload['to'] ?? '').toString());
          final typeStat = await FileSystemEntity.type(from);
          if (typeStat == FileSystemEntityType.directory) {
            await Directory(from).rename(to);
          } else {
            await File(from).rename(to);
          }
          onChanged?.call();
          await send({
            'type': 'fs.op.res',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {'ok': true},
          });
          break;

        case 'fs.delete':
          final target = resolveSafe((payload['path'] ?? '').toString());
          if (target == rootPath) {
            await sendErr('拒绝删除沙盒根目录');
            return;
          }
          final typeStat = await FileSystemEntity.type(target);
          if (typeStat == FileSystemEntityType.directory) {
            await Directory(target).delete(recursive: true);
          } else if (typeStat != FileSystemEntityType.notFound) {
            await File(target).delete();
          }
          onChanged?.call();
          await send({
            'type': 'fs.op.res',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {'ok': true},
          });
          break;

        case 'fs.download':
          final target = resolveSafe((payload['path'] ?? '').toString());
          final file = File(target);
          if (!await file.exists()) {
            await sendErr('文件不存在');
            return;
          }
          final len = await file.length();
          if (len > maxFileBytes) {
            await sendErr('文件超过 50 MB 上限');
            return;
          }
          final name = file.uri.pathSegments.where((s) => s.isNotEmpty).last;
          final tid = reqId.isNotEmpty ? reqId : 'dl-${randomHex(4)}';
          var idx = 0;
          var carry = BytesBuilder(copy: false);
          await for (final block in file.openRead()) {
            carry.add(block);
            if (carry.length >= fileChunkBytes) {
              final buf = carry.takeBytes();
              var off = 0;
              while (off + fileChunkBytes <= buf.length) {
                final slice = Uint8List.sublistView(
                  buf,
                  off,
                  off + fileChunkBytes,
                );
                await send({
                  'type': 'fs.downloadChunk',
                  if (reqId.isNotEmpty) 'reqId': reqId,
                  'payload': {
                    'transferId': tid,
                    'name': name,
                    'size': len,
                    'index': idx++,
                    'dataB64': base64Encode(slice),
                  },
                });
                off += fileChunkBytes;
              }
              if (off < buf.length) {
                carry.add(Uint8List.sublistView(buf, off));
              }
            }
          }
          if (carry.isNotEmpty) {
            final rem = carry.takeBytes();
            await send({
              'type': 'fs.downloadChunk',
              if (reqId.isNotEmpty) 'reqId': reqId,
              'payload': {
                'transferId': tid,
                'name': name,
                'size': len,
                'index': idx++,
                'dataB64': base64Encode(rem),
              },
            });
          }
          final digestHex = await sha256HexStream(file.openRead());
          await send({
            'type': 'fs.downloadEnd',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {
              'transferId': tid,
              'name': name,
              'size': len,
              'sha256': digestHex,
            },
          });
          break;

        case 'fs.uploadStart':
          final dir = resolveSafe((payload['dir'] ?? '').toString());
          var rawName = (payload['name'] ?? '')
              .toString()
              .replaceAll('\\', '/')
              .split('/')
              .last
              .trim();
          if (rawName.isEmpty ||
              rawName == '.' ||
              rawName == '..' ||
              rawName.startsWith('.pulsedesk-up-')) {
            rawName = 'upload.bin';
          }
          var tid = (payload['transferId'] ?? '').toString().trim();
          if (tid.isEmpty) tid = reqId;
          final declaredSize = (payload['size'] is num)
              ? (payload['size'] as num).toInt()
              : 0;
          if (declaredSize > maxFileBytes) {
            await sendErr('文件超过 50 MB 上限', transferId: tid);
            return;
          }
          final target = resolveSafe('$dir/$rawName');
          await Directory(dir).create(recursive: true);
          final tmpPath = '$dir/.pulsedesk-up-${randomHex(6)}.tmp';
          final sink = File(tmpPath).openWrite();
          _uploads[tid] = _ActiveUploadState(
            tmpPath: tmpPath,
            targetPath: target,
            sink: sink,
          );
          await send({
            'type': 'fs.uploadAck',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {'transferId': tid, 'ok': true},
          });
          break;

        case 'fs.uploadChunk':
          final tid = (payload['transferId'] ?? '').toString();
          final u = _uploads[tid];
          if (u == null) return;
          final chunk = decodeBase64Nullable(payload['dataB64']);
          if (chunk == null) return;
          if (u.total + chunk.length > maxFileBytes) {
            _uploads.remove(tid);
            await u.sink.close();
            try {
              await File(u.tmpPath).delete();
            } catch (_) {}
            await sendErr('文件超过 50 MB 上限，已中止上传', transferId: tid);
            return;
          }
          u.sink.add(chunk);
          u.total += chunk.length;
          break;

        case 'fs.uploadEnd':
          final tid = (payload['transferId'] ?? '').toString();
          final u = _uploads.remove(tid);
          if (u == null) {
            await sendErr('上传会话不存在', transferId: tid);
            return;
          }
          await u.sink.flush();
          await u.sink.close();
          final actualSha = await sha256HexStream(File(u.tmpPath).openRead());
          final expectedSha = (payload['sha256'] ?? '')
              .toString()
              .trim()
              .toLowerCase();
          if (expectedSha.isNotEmpty && actualSha != expectedSha) {
            try {
              await File(u.tmpPath).delete();
            } catch (_) {}
            await sendErr('SHA-256 校验不一致，已丢弃文件', transferId: tid);
            return;
          }
          await File(u.tmpPath).rename(u.targetPath);
          onChanged?.call();
          await send({
            'type': 'fs.uploadDone',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {
              'transferId': tid,
              'ok': true,
              'path': toDisplayPath(u.targetPath),
              'sha256': actualSha,
            },
          });
          break;
      }
    } catch (e) {
      await sendErr(_sanitizeFsError(e));
    }
  }
}

class _HostSessionHandle {
  final String id;
  final String remoteAddr;
  final String transport;
  final String mode;
  final EncryptedSessionConn conn;
  final SandboxedFileJail jail;
  bool paused = false;
  bool forceKeyframe = true;
  int lastSentSeq = 0;
  int lastAckSeq = 0;
  int fps = 10;
  int quality = 65;
  bool closed = false;

  _HostSessionHandle({
    required this.id,
    required this.remoteAddr,
    required this.transport,
    required this.mode,
    required this.conn,
    required this.jail,
  });

  Future<void> close({bool sendKick = false, String reason = ''}) async {
    if (closed) return;
    closed = true;
    if (sendKick) {
      try {
        await conn.writeJson({
          'type': 'host.kick',
          'payload': {'message': reason},
        });
      } catch (_) {}
    }
    await jail.cleanupUploads();
    await conn.close();
  }
}

class _FailCounter {
  int count = 0;
  DateTime until = DateTime.now();
}

/// Bidirectional Mobile Host Engine allowing PC or another Mobile device
/// to remotely view & control this Android/iOS device and transfer files over E2EE.
class MobileHostEngine extends ChangeNotifier {
  final NativeBridge nativeBridge;

  late final String storageDir;
  late final String sharedFilesDir;
  late final DeviceIdentity identity;
  late final MobileConfigStore configStore;

  ServerSocket? _directServer;
  RendezvousClient? _primaryRc;
  RendezvousClient? _standbyRc;

  NativePlatformStatus _platformStatus = const NativePlatformStatus(
    os: 'mobile',
    hostname: 'PulseDesk-Mobile',
    storageDir: '',
    screenCaptureActive: false,
    accessibilityActive: false,
    screenWidth: 1080,
    screenHeight: 2400,
  );

  GeoDecision _decision = const GeoDecision(
    mode: 'auto',
    primary: ServerEndpoint(
      node: 'cn',
      label: '中国大陆节点 (VPS)',
      shortLabel: '大陆节点 (VPS)',
      idServer: defaultCnServer,
      relayServer: defaultCnRelay,
      serverKey: defaultCnKey,
    ),
    detectedRegion: 'AUTO',
    reason: '正在检测网络分流节点...',
  );

  String _tempPass = generatePass6();
  String _fixedPass = '';
  bool _viewOnly = false;
  bool _paused = false;
  bool _initialized = false;
  bool _disposed = false;

  final Map<String, _HostSessionHandle> _sessions = {};
  final Map<String, _FailCounter> _fails = {};
  final List<HostActivityEntry> _activities = [];
  List<InboxFileEntry> _inboxEntries = const [];

  MobileHostEngine({NativeBridge? bridge})
    : nativeBridge = bridge ?? NativeBridge();

  bool get isInitialized => _initialized;
  NativePlatformStatus get platformStatus => _platformStatus;
  GeoDecision get decision => _decision;
  String get tempPass => _tempPass;
  bool get hasFixedPass => _fixedPass.isNotEmpty;
  bool get viewOnly => _viewOnly;
  bool get paused => _paused;
  int get directPort => _directServer?.port ?? 0;

  bool get serverConnected => _primaryRc?.isConnected ?? false;
  bool get standbyConnected => _standbyRc?.isConnected ?? false;
  String get natType => _primaryRc?.natType ?? 'unknown';
  String get serverError => _primaryRc?.lastError ?? '';

  RendezvousClient? get primaryRendezvous => _primaryRc;
  RendezvousClient? get standbyRendezvous => _standbyRc;

  List<HostActivityEntry> get activities => List.unmodifiable(_activities);
  List<InboxFileEntry> get inboxEntries => _inboxEntries;

  List<ActiveIncomingSessionInfo> get activeSessions => _sessions.values
      .map(
        (s) => ActiveIncomingSessionInfo(
          id: s.id,
          remoteAddr: s.remoteAddr,
          transport: s.transport,
          mode: s.mode,
        ),
      )
      .toList();

  Future<void> refreshInboxEntries() async {
    if (_disposed) return;
    try {
      final dir = Directory(sharedFilesDir);
      if (!await dir.exists()) {
        _inboxEntries = const [];
        _safeNotify();
        return;
      }
      final list = <InboxFileEntry>[];
      await for (final entity in dir.list(followLinks: false)) {
        final name = entity.uri.pathSegments
            .where((s) => s.isNotEmpty)
            .lastOrNull;
        if (name == null || name.startsWith('.pulsedesk-up-')) continue;
        final stat = await entity.stat();
        final isDir = stat.type == FileSystemEntityType.directory;
        list.add(
          InboxFileEntry(
            name: name,
            path: entity.absolute.path,
            isDir: isDir,
            sizeBytes: isDir ? 0 : stat.size,
          ),
        );
      }
      list.sort((a, b) {
        if (a.isDir != b.isDir) return a.isDir ? -1 : 1;
        return a.name.toLowerCase().compareTo(b.name.toLowerCase());
      });
      _inboxEntries = List<InboxFileEntry>.unmodifiable(list);
      _safeNotify();
    } catch (_) {}
  }

  Future<void> initialize() async {
    if (_initialized) return;
    _platformStatus = await nativeBridge.getPlatformStatus();
    storageDir = _platformStatus.storageDir;
    sharedFilesDir = '$storageDir/shared_files';
    await SandboxedFileJail(sharedFilesDir).ensureInitialized();
    await refreshInboxEntries();

    identity = await DeviceIdentity.loadOrCreate(storageDir);
    configStore = MobileConfigStore(storageDir);
    await configStore.load();

    _directServer = await ServerSocket.bind(InternetAddress.anyIPv4, 0);
    _directServer!.listen((Socket sock) {
      unawaited(
        _servePeerConn(
          ByteStreamConn.fromSocket(sock),
          transport: 'direct',
          preferPrimary: true,
        ),
      );
    });

    _primaryRc = RendezvousClient(
      identity: identity,
      directPortGetter: () => directPort,
      onIncoming: (push) => unawaited(_handleIncoming(push, fromPrimary: true)),
      onStatus: (connected, nat, _, errMsg) {
        if (connected) {
          _log('ok', '已接入 ${_decision.primary.label} (通道: $nat)');
        } else if (errMsg.isNotEmpty) {
          _log('warn', errMsg);
        }
        _safeNotify();
      },
    );

    _standbyRc = RendezvousClient(
      identity: identity,
      directPortGetter: () => directPort,
      onIncoming: (push) =>
          unawaited(_handleIncoming(push, fromPrimary: false)),
      onStatus: (connected, _, _, _) {
        if (connected && _decision.secondary != null) {
          _log('info', '跨区互通待命节点已就绪 (${_decision.secondary!.shortLabel})');
        }
        _safeNotify();
      },
    );

    _initialized = true;
    _log(
      'info',
      '本机直连端口 $directPort · 识别码 ${formatId(identity.id)}',
    );
    _safeNotify();
    await applyRouting();
  }

  Future<void> refreshPlatformStatus() async {
    _platformStatus = await nativeBridge.getPlatformStatus();
    _safeNotify();
  }

  Future<bool> startMobileScreenShare() async {
    final ok = await nativeBridge.requestScreenCapture();
    await refreshPlatformStatus();
    if (ok) {
      _log('ok', '已开启本机屏幕画面采集，允许主控端实时查看画面');
    } else {
      _log('warn', '屏幕画面录制授权未开启或已取消');
    }
    return ok;
  }

  Future<void> stopMobileScreenShare() async {
    await nativeBridge.stopScreenCapture();
    await refreshPlatformStatus();
    _log('info', '已停止本机屏幕画面采集');
  }

  Future<void> openAccessibilitySettings() async {
    await nativeBridge.openAccessibilitySettings();
  }

  Future<void> applyRouting() async {
    final cfg = configStore.config;
    final dec = await resolveGeoRouting(cfg);
    _decision = dec;

    _primaryRc?.stop();
    _standbyRc?.stop();

    if (dec.primary.isConfigured) {
      if (dec.reason.isNotEmpty) {
        _log('info', dec.reason);
      }
      _primaryRc?.start(
        dec.primary.idServer,
        dec.primary.relayServer,
        dec.primary.serverKey,
      );
    }

    if (dec.enableStandby &&
        dec.secondary != null &&
        dec.secondary!.isConfigured &&
        dec.secondary!.idServer != dec.primary.idServer) {
      _standbyRc?.start(
        dec.secondary!.idServer,
        dec.secondary!.relayServer,
        dec.secondary!.serverKey,
      );
    }
    _safeNotify();
  }

  Future<void> updateConfig(MobileClientConfig nextConfig) async {
    await configStore.save(nextConfig);
    await applyRouting();
  }

  String refreshTempPass() {
    _tempPass = generatePass6();
    _fails.clear();
    _log('info', '已刷新 6 位临时访问密码');
    _safeNotify();
    return _tempPass;
  }

  void setFixedPass(String pass) {
    _fixedPass = pass.trim();
    _fails.clear();
    _log(
      'info',
      _fixedPass.isNotEmpty ? '已设置固定访问密码 (仅驻留内存)' : '已清除固定访问密码',
    );
    _safeNotify();
  }

  void setFlags({bool? viewOnly, bool? paused}) {
    if (viewOnly != null) _viewOnly = viewOnly;
    if (paused != null) _paused = paused;
    for (final s in _sessions.values) {
      final sessViewOnly = _viewOnly || s.mode == 'view';
      unawaited(
        s.conn.writeJson({
          'type': 'host.updateCaps',
          'payload': {
            'viewOnly': sessViewOnly,
            'capabilities': {
              'terminal': false,
              'tunnel': false,
              'files': true,
              'control': !sessViewOnly,
            },
          },
        }).catchError((_) {}),
      );
    }
    _safeNotify();
  }

  Future<int> kickAll([String reason = '移动端已手动断开所有远程会话']) async {
    final list = _sessions.values.toList();
    _sessions.clear();
    for (final s in list) {
      await s.close(sendKick: true, reason: reason);
    }
    if (list.isNotEmpty) {
      _log('warn', '已断开 ${list.length} 个远程连接');
    }
    _safeNotify();
    return list.length;
  }

  Future<List<bool>> queryOnlineMerged(List<String> ids) async {
    if (ids.isEmpty) return const [];
    List<bool>? p;
    List<bool>? s;
    try {
      if (_primaryRc?.isConnected == true) {
        p = await _primaryRc!.onlineQuery(ids);
      }
    } catch (_) {}
    try {
      if (_standbyRc?.isConnected == true) {
        s = await _standbyRc!.onlineQuery(ids);
      }
    } catch (_) {}
    return List<bool>.generate(ids.length, (i) {
      final a = (p != null && i < p.length && p[i]);
      final b = (s != null && i < s.length && s[i]);
      return a || b;
    });
  }

  void _log(String level, String message) {
    _activities.insert(
      0,
      HostActivityEntry(
        timeMs: DateTime.now().millisecondsSinceEpoch,
        level: level,
        message: message,
      ),
    );
    if (_activities.length > 30) {
      _activities.removeRange(30, _activities.length);
    }
  }

  void _safeNotify() {
    if (!_disposed) {
      notifyListeners();
    }
  }

  (Uint8List?, List<Uint8List>) _collectServerCerts(bool preferPrimary) {
    final pCert = _primaryRc?.signedCert;
    final sCert = _standbyRc?.signedCert;
    final list = <Uint8List>[];
    if (preferPrimary) {
      if (pCert != null && pCert.isNotEmpty) list.add(pCert);
      if (sCert != null && sCert.isNotEmpty) list.add(sCert);
    } else {
      if (sCert != null && sCert.isNotEmpty) list.add(sCert);
      if (pCert != null && pCert.isNotEmpty) list.add(pCert);
    }
    if (list.isEmpty) return (null, const []);
    return (list.first, list.sublist(1));
  }

  bool _isIpLocked(String remoteKey) {
    final f = _fails[remoteKey];
    if (f == null) return false;
    if (DateTime.now().isAfter(f.until)) {
      _fails.remove(remoteKey);
      return false;
    }
    return f.count >= 5;
  }

  void _recordFail(String remoteKey) {
    final now = DateTime.now();
    if (_fails.length > 512) {
      _fails.removeWhere((_, entry) => now.isAfter(entry.until));
    }
    final f = _fails.putIfAbsent(remoteKey, _FailCounter.new);
    if (now.isAfter(f.until)) {
      f.count = 0;
    }
    f.count++;
    f.until = now.add(const Duration(minutes: 5));
  }

  Future<void> _handleIncoming(
    IncomingSessionPush push, {
    required bool fromPrimary,
  }) async {
    final ep = fromPrimary ? _decision.primary : _decision.secondary;
    if (ep == null || !ep.isConfigured) return;

    final relayAddr = resolveRelayAddr(
      relayFromServer: push.relayServer,
      configuredRelay: ep.relayServer,
      idServer: ep.idServer,
    );

    try {
      final raw = await dialRelayAndJoin(
        relayAddr: relayAddr,
        serverKey: ep.serverKey,
        sessionUuid: push.sessionUuid,
      );
      final transport = (ep.node == 'cn' || ep.node == 'global')
          ? 'relay:${ep.node}'
          : 'relay';
      await _servePeerConn(
        raw,
        transport: transport,
        preferPrimary: fromPrimary,
        peerIpOverride: push.fromIp,
      );
    } catch (_) {}
  }

  Future<void> _servePeerConn(
    ByteStreamConn raw, {
    required String transport,
    required bool preferPrimary,
    String? peerIpOverride,
  }) async {
    final remoteIp =
        (peerIpOverride != null && peerIpOverride.trim().isNotEmpty)
        ? peerIpOverride.trim()
        : (raw.peerIp.isNotEmpty ? raw.peerIp : 'relay-peer');
    final (primCert, altCerts) = _collectServerCerts(preferPrimary);
    final passSalt = randomBytes(16);

    HostHandshakeResult hs;
    try {
      hs = await handshakeAsHost(
        raw: raw,
        identity: identity,
        primaryCert: primCert,
        altCerts: altCerts,
        passSalt: passSalt,
      );
    } catch (_) {
      await raw.close();
      return;
    }

    final econn = hs.conn;
    Map<String, dynamic> authEnv;
    try {
      final wf = await econn.readFrame(
        maxSignalingFrame,
        timeout: const Duration(seconds: 15),
      );
      if (wf.msgType != msgJson) {
        await econn.close();
        return;
      }
      final decoded = jsonDecode(utf8.decode(wf.payload));
      if (decoded is! Map<String, dynamic> || decoded['type'] != 'auth.proof') {
        await econn.close();
        return;
      }
      authEnv = decoded;
    } catch (_) {
      await econn.close();
      return;
    }

    final authPayload = (authEnv['payload'] is Map<String, dynamic>)
        ? (authEnv['payload'] as Map<String, dynamic>)
        : <String, dynamic>{};
    final proof = decodeBase64Nullable(authPayload['proof']);
    var mode = (authPayload['mode'] ?? 'desktop').toString().trim();
    if (mode.isEmpty) mode = 'desktop';

    if (_paused) {
      await econn.writeJson({
        'type': 'auth.result',
        'payload': {'ok': false, 'error': '移动端被控已暂停接受新连接'},
      }).catchError((_) {});
      await econn.close();
      return;
    }

    if (_isIpLocked(remoteIp)) {
      await econn.writeJson({
        'type': 'auth.result',
        'payload': {'ok': false, 'error': '密码错误次数过多，已锁定 5 分钟'},
      }).catchError((_) {});
      await econn.close();
      return;
    }

    var authOk = false;
    if (proof != null && proof.isNotEmpty) {
      final tk = await derivePassKey(_tempPass, passSalt);
      if (await verifyAuthProof(
        passKey32: tk,
        transcript32: hs.transcript,
        candidateProof: proof,
      )) {
        authOk = true;
      }
      if (!authOk && _fixedPass.isNotEmpty) {
        final fk = await derivePassKey(_fixedPass, passSalt);
        if (await verifyAuthProof(
          passKey32: fk,
          transcript32: hs.transcript,
          candidateProof: proof,
        )) {
          authOk = true;
        }
      }
    }

    if (!authOk) {
      _recordFail(remoteIp);
      _log('warn', '拒绝来自 $remoteIp 的错误密码尝试 ($transport)');
      _safeNotify();
      await econn.writeJson({
        'type': 'auth.result',
        'payload': {'ok': false, 'error': '访问密码不正确'},
      }).catchError((_) {});
      await econn.close();
      return;
    }

    _fails.remove(remoteIp);
    await refreshPlatformStatus();

    final jail = SandboxedFileJail(
      sharedFilesDir,
      onChanged: () => unawaited(refreshInboxEntries()),
    );
    await jail.ensureInitialized();

    final sess = _HostSessionHandle(
      id: 'mhost-${randomHex(4)}',
      remoteAddr: remoteIp,
      transport: transport,
      mode: mode,
      conn: econn,
      jail: jail,
    );
    if (mode == 'files' || mode == 'terminal' || mode == 'tunnel') {
      sess.paused = true;
    }
    _sessions[sess.id] = sess;

    await econn.writeJson({
      'type': 'auth.result',
      'payload': {
        'ok': true,
        'hostname': _platformStatus.hostname,
        'os': _platformStatus.os,
        'arch': 'arm64',
        'width': _platformStatus.screenWidth,
        'height': _platformStatus.screenHeight,
        'viewOnly': _viewOnly || mode == 'view',
        'capabilities': {
          'terminal': false,
          'tunnel': false,
          'files': true,
          'control': !_viewOnly && mode != 'view',
        },
      },
    });

    _log('ok', '主控端 $remoteIp 已建立 E2EE 会话 ($transport / $mode)');
    _safeNotify();

    unawaited(_captureLoop(sess));

    try {
      while (!sess.closed) {
        final wf = await econn.readFrame(maxSessionFrame);
        if (wf.msgType != msgJson) continue;
        final decoded = jsonDecode(utf8.decode(wf.payload));
        if (decoded is! Map<String, dynamic>) continue;

        final type = (decoded['type'] ?? '').toString();
        final reqId = (decoded['reqId'] ?? '').toString();
        final payload = (decoded['payload'] is Map<String, dynamic>)
            ? (decoded['payload'] as Map<String, dynamic>)
            : <String, dynamic>{};
        final canCtrl = !_viewOnly && sess.mode != 'view';

        if (type == 'session.bye') {
          break;
        } else if (type == 'ping') {
          await econn.writeJson({
            'type': 'pong',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {'ts': payload['ts'] ?? 0},
          });
        } else if (type == 'desktop.pause') {
          sess.paused = true;
        } else if (type == 'desktop.resume') {
          sess.paused = false;
          sess.forceKeyframe = true;
        } else if (type == 'desktop.keyframe') {
          sess.paused = false;
          sess.forceKeyframe = true;
        } else if (type == 'desktop.ack') {
          final ack = (payload['seq'] is num)
              ? (payload['seq'] as num).toInt()
              : 0;
          if (ack > sess.lastAckSeq) {
            sess.lastAckSeq = ack;
          }
        } else if (type == 'desktop.config') {
          final f = (payload['fps'] is num)
              ? (payload['fps'] as num).toInt()
              : 0;
          final q = (payload['quality'] is num)
              ? (payload['quality'] as num).toInt()
              : 0;
          if (f >= 1 && f <= 30) sess.fps = f;
          if (q >= 25 && q <= 95) sess.quality = q;
          sess.forceKeyframe = true;
        } else if (type == 'input.mouse' && canCtrl) {
          await nativeBridge.injectTouch(
            op: (payload['op'] ?? 'click').toString(),
            nx: (payload['nx'] is num) ? (payload['nx'] as num).toDouble() : 0,
            ny: (payload['ny'] is num) ? (payload['ny'] as num).toDouble() : 0,
            button: (payload['button'] ?? 'left').toString(),
            deltaY: (payload['deltaY'] is num)
                ? (payload['deltaY'] as num).toDouble()
                : 0,
          );
        } else if (type == 'input.key' && canCtrl) {
          await nativeBridge.injectKey(
            op: (payload['op'] ?? 'press').toString(),
            key: (payload['key'] ?? '').toString(),
            text: (payload['text'] ?? '').toString(),
          );
        } else if (type == 'input.text' && canCtrl) {
          final txt = (payload['text'] ?? '').toString();
          if (txt.isNotEmpty) {
            await nativeBridge.injectKey(op: 'text', key: '', text: txt);
          }
        } else if (type == 'input.shortcut' && canCtrl) {
          await nativeBridge.injectShortcut(
            (payload['action'] ?? '').toString(),
          );
        } else if (type == 'clipboard.set' && canCtrl) {
          final ok = await nativeBridge.setClipboard(
            (payload['text'] ?? '').toString(),
          );
          await econn.writeJson({
            'type': 'clipboard.ack',
            if (reqId.isNotEmpty) 'reqId': reqId,
            'payload': {'ok': ok},
          });
        } else if (type.startsWith('fs.')) {
          await jail.handleMessage(
            decoded,
            (reply) => econn.writeJson(reply),
          );
        } else if (type == 'term.open') {
          final termId = (payload['termId'] ?? 'default').toString();
          await econn.writeJson({
            'type': 'term.data',
            'payload': {
              'termId': termId,
              'data': '[移动端沙盒提示] Android / iOS 系统安全沙盒限制交互式 Shell 终端；请使用「文件管理」进行双向 E2EE 文件收发。\r\n',
            },
          });
        }
      }
    } catch (_) {
    } finally {
      _sessions.remove(sess.id);
      await sess.close();
      _log('info', '主控端 $remoteIp 已断开连接');
      _safeNotify();
    }
  }

  Future<void> _captureLoop(_HostSessionHandle sess) async {
    var seq = 0;
    var hadErr = false;
    DateTime? lastStatusPush;
    Uint8List? lastBytes;
    var lastW = 0;
    var lastH = 0;
    var lastSendTime = DateTime.fromMillisecondsSinceEpoch(0);
    final iterSw = Stopwatch();

    while (!sess.closed) {
      iterSw.reset();
      iterSw.start();

      final inFlight = sess.lastSentSeq - sess.lastAckSeq;
      final ackStalled =
          DateTime.now().difference(lastSendTime) >
          const Duration(milliseconds: 1200);

      if (!sess.paused && (inFlight < 3 || sess.forceKeyframe || ackStalled)) {
        final frame = await nativeBridge.captureFrameJpeg(sess.quality);
        if (frame == null || frame.jpegBytes.isEmpty) {
          hadErr = true;
          final now = DateTime.now();
          if (lastStatusPush == null ||
              now.difference(lastStatusPush) >= const Duration(seconds: 3)) {
            lastStatusPush = now;
            try {
              await sess.conn.writeJson({
                'type': 'desktop.status',
                'payload': {
                  'ok': false,
                  'error': Platform.isIOS
                      ? '请在被控 iPhone/iPad 的 PulseDesk「本机被控」页点击「开启 ReplayKit 屏幕广播」'
                      : '请在被控手机 PulseDesk「本机被控」页点击「开启屏幕共享录制授权」',
                  'captureMode': Platform.isIOS ? 'replaykit' : 'mediaprojection',
                },
              });
            } catch (_) {
              return;
            }
          }
        } else {
          if (hadErr) {
            hadErr = false;
            try {
              await sess.conn.writeJson({
                'type': 'desktop.status',
                'payload': {
                  'ok': true,
                  'captureMode': Platform.isIOS ? 'replaykit' : 'mediaprojection',
                },
              });
            } catch (_) {
              return;
            }
          }

          final now = DateTime.now();
          final isDuplicate =
              !sess.forceKeyframe &&
              lastBytes != null &&
              frame.width == lastW &&
              frame.height == lastH &&
              now.difference(lastSendTime) <
                  const Duration(milliseconds: 1500) &&
              _bytesEqual(lastBytes, frame.jpegBytes);

          if (!isDuplicate) {
            seq++;
            sess.lastSentSeq = seq;
            sess.forceKeyframe = false;
            lastSendTime = now;
            lastBytes = frame.jpegBytes;
            lastW = frame.width;
            lastH = frame.height;

            final packed = packScreenFrame(
              frameType: frameTypeJpeg,
              width: frame.width,
              height: frame.height,
              seq: seq,
              payload: frame.jpegBytes,
            );
            try {
              await sess.conn.writeFrame(msgScreenFrame, packed);
            } catch (_) {
              return;
            }
          }
        }
      }

      iterSw.stop();
      final targetMs = (1000 / sess.fps.clamp(1, 30)).round();
      final remainMs = (targetMs - iterSw.elapsedMilliseconds).clamp(12, 1000);
      await Future<void>.delayed(Duration(milliseconds: remainMs));
    }
  }

  @override
  void dispose() {
    _disposed = true;
    unawaited(stop());
    super.dispose();
  }

  Future<void> stop() async {
    await kickAll('被控端已退出');
    _primaryRc?.stop();
    _standbyRc?.stop();
    try {
      await _directServer?.close();
    } catch (_) {}
    _directServer = null;
  }
}
