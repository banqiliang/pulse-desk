import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/foundation.dart';

import 'e2ee_crypto.dart';
import 'host_engine.dart';
import 'rendezvous_client.dart';
import 'wire_stream.dart';

class RemoteFileEntry {
  final String name;
  final String path;
  final bool isDir;
  final int size;
  final int mtimeMs;

  const RemoteFileEntry({
    required this.name,
    required this.path,
    required this.isDir,
    required this.size,
    required this.mtimeMs,
  });

  factory RemoteFileEntry.fromJson(Map<String, dynamic> json) {
    return RemoteFileEntry(
      name: (json['name'] ?? '').toString(),
      path: (json['path'] ?? '/').toString(),
      isDir: json['isDir'] == true,
      size: (json['size'] is num) ? (json['size'] as num).toInt() : 0,
      mtimeMs: (json['mtimeMs'] is num) ? (json['mtimeMs'] as num).toInt() : 0,
    );
  }
}

class _DownloadWaiter {
  final Completer<({String name, Uint8List bytes, String sha256})> completer;
  final BytesBuilder builder = BytesBuilder(copy: false);
  String name = 'download.bin';
  int totalBytes = 0;

  _DownloadWaiter(this.completer);
}

const int _maxTerminalChars = 65536;

bool _shouldTrySecondaryNode(ConnectRes? res, Object err) {
  if (res != null) {
    if (res.code == 'ID_NOT_FOUND' || res.code == 'PEER_OFFLINE') return true;
    if (res.code == 'BAD_KEY') return false;
  }
  final s = err.toString().toLowerCase();
  return s.contains('未找到') ||
      s.contains('不在线') ||
      s.contains('未在线') ||
      s.contains('不存在') ||
      s.contains('未连接') ||
      s.contains('已断开') ||
      s.contains('超时') ||
      s.contains('offline') ||
      s.contains('not found');
}

/// Active E2EE Controller Session from Mobile to any PC or Mobile Host.
class MobileControllerSession extends ChangeNotifier {
  final String id;
  final String targetId;
  final String mode;
  final String transport; // lan | p2p | relay
  final String viaNode; // cn | global | custom
  final Map<String, dynamic> hostInfo;
  final EncryptedSessionConn _econn;

  Uint8List? _latestImageBytes;
  int _remoteWidth;
  int _remoteHeight;
  int _framesInWindow = 0;
  DateTime _fpsWindowStart = DateTime.now();
  double _currentFps = 0;
  int _latencyMs = 0;
  String _desktopStatusError = '';
  bool _closed = false;
  String _closedReason = '';
  String _terminalOutput = '';

  final Map<String, Completer<Map<String, dynamic>>> _pendingReq = {};
  final Map<String, _DownloadWaiter> _pendingDownloads = {};
  Timer? _pingTimer;

  MobileControllerSession._({
    required this.id,
    required this.targetId,
    required this.mode,
    required this.transport,
    required this.viaNode,
    required this.hostInfo,
    required this._econn,
  }) : _remoteWidth = (hostInfo['width'] is num)
           ? (hostInfo['width'] as num).toInt()
           : 1280,
       _remoteHeight = (hostInfo['height'] is num)
           ? (hostInfo['height'] as num).toInt()
           : 720 {
    unawaited(_readLoop());
    _pingTimer = Timer.periodic(const Duration(seconds: 4), (_) {
      if (!_closed) unawaited(sendPing());
    });
    unawaited(sendPing());
  }

  Uint8List? get latestImageBytes => _latestImageBytes;
  int get remoteWidth => _remoteWidth;
  int get remoteHeight => _remoteHeight;
  double get currentFps => _currentFps;
  int get latencyMs => _latencyMs;
  String get desktopStatusError => _desktopStatusError;
  bool get isClosed => _closed;
  String get closedReason => _closedReason;
  String get terminalOutput => _terminalOutput;

  String get remoteHostname => (hostInfo['hostname'] ?? targetId).toString();
  String get remoteOs => (hostInfo['os'] ?? 'remote').toString();
  bool get viewOnly => hostInfo['viewOnly'] == true || mode == 'view';

  bool get supportsTerminal {
    final caps = hostInfo['capabilities'];
    if (caps is Map) {
      return caps['terminal'] == true;
    }
    return false;
  }

  static Future<MobileControllerSession> connect({
    required MobileHostEngine hostEngine,
    required String targetId,
    required String password,
    String mode = 'desktop',
    bool forceRelay = false,
  }) async {
    final nid = normalizeId(targetId);
    if (nid.length < 6) {
      throw ArgumentError('请输入有效的 9 位设备识别码');
    }
    if (password.trim().isEmpty) {
      throw ArgumentError('请输入被控端访问密码');
    }

    final cfg = hostEngine.configStore.config;
    final effectiveForceRelay = forceRelay || cfg.alwaysRelay;
    var ep = hostEngine.decision.primary;
    final primaryRc = hostEngine.primaryRendezvous;

    ConnectRes? connectRes;
    Object? firstErr;

    try {
      if (primaryRc != null && primaryRc.isConnected) {
        connectRes = await primaryRc.requestConnect(nid, effectiveForceRelay);
      } else {
        connectRes = await requestConnectOneShot(
          endpoint: ep,
          targetId: nid,
          forceRelay: effectiveForceRelay,
        );
      }
    } catch (e) {
      firstErr = e;
      final resFromErr = (e is ConnectResException) ? e.response : null;
      final sec = hostEngine.decision.secondary;
      if (sec != null &&
          sec.isConfigured &&
          sec.idServer != ep.idServer &&
          _shouldTrySecondaryNode(resFromErr, e)) {
        try {
          final standby = hostEngine.standbyRendezvous;
          if (standby != null && standby.isConnected) {
            connectRes = await standby.requestConnect(nid, effectiveForceRelay);
          } else {
            connectRes = await requestConnectOneShot(
              endpoint: sec,
              targetId: nid,
              forceRelay: effectiveForceRelay,
            );
          }
          ep = sec;
          firstErr = null;
        } catch (_) {}
      }
    }

    if (connectRes == null) {
      throw firstErr ?? StateError('无法连接信令服务器');
    }

    ByteStreamConn? rawConn;
    var transport = 'relay';

    if (!effectiveForceRelay &&
        (connectRes.mode == 'lan' || connectRes.mode == 'p2p') &&
        connectRes.directAddrs.isNotEmpty) {
      for (final addr in connectRes.directAddrs) {
        final hp = parseServerHostPort(addr, 21118);
        if (hp == null) continue;
        try {
          rawConn = await ByteStreamConn.connectTcp(
            hp.host,
            hp.port,
            timeout: const Duration(milliseconds: 1500),
          );
          transport = connectRes.mode;
          break;
        } catch (_) {}
      }
    }

    if (rawConn == null) {
      final relayAddr = resolveRelayAddr(
        relayFromServer: connectRes.relayServer,
        configuredRelay: ep.relayServer,
        idServer: ep.idServer,
      );
      rawConn = await dialRelayAndJoin(
        relayAddr: relayAddr,
        serverKey: ep.serverKey,
        sessionUuid: connectRes.sessionUuid,
      );
      transport = 'relay';
    }

    ControllerHandshakeResult hs;
    try {
      final serverPub = parseServerEdPub(ep.serverKey);
      hs = await handshakeAsController(
        raw: rawConn,
        targetId: nid,
        serverPub32: serverPub,
      );
    } catch (_) {
      await rawConn.close();
      rethrow;
    }

    final econn = hs.conn;
    try {
      final passKey = await derivePassKey(password, hs.passSalt);
      final proof = await computeAuthProof(passKey, hs.transcript);
      await econn.writeJson({
        'type': 'auth.proof',
        'payload': {
          'proof': base64Encode(proof),
          'mode': mode,
        },
      });

      final wf = await econn.readFrame(
        maxSignalingFrame,
        timeout: const Duration(seconds: 15),
      );
      if (wf.msgType != msgJson) {
        throw StateError('认证响应格式无效');
      }
      final authEnv = jsonDecode(utf8.decode(wf.payload));
      if (authEnv is! Map<String, dynamic> ||
          authEnv['type'] != 'auth.result' ||
          authEnv['payload'] is! Map<String, dynamic>) {
        throw StateError('无效的被控端认证响应');
      }
      final payload = authEnv['payload'] as Map<String, dynamic>;
      if (payload['ok'] != true) {
        final msg = (payload['error'] ?? '访问密码错误或被拒绝').toString();
        throw StateError(msg);
      }

      await hostEngine.configStore.recordRecent(nid, mode, transport);

      return MobileControllerSession._(
        id: 'mctrl-${randomHex(6)}',
        targetId: nid,
        mode: mode,
        transport: transport,
        viaNode: ep.node,
        hostInfo: payload,
        econn: econn,
      );
    } catch (_) {
      await econn.close();
      rethrow;
    }
  }

  String _resolveDownloadKey(String reqId, Map<String, dynamic> payload) {
    if (reqId.isNotEmpty && _pendingDownloads.containsKey(reqId)) {
      return reqId;
    }
    final tid = (payload['transferId'] ?? '').toString();
    if (tid.isNotEmpty && _pendingDownloads.containsKey(tid)) {
      return tid;
    }
    if (_pendingDownloads.length == 1) {
      return _pendingDownloads.keys.first;
    }
    return reqId;
  }

  Future<void> _readLoop() async {
    var reason = '远程连接已断开';
    try {
      while (!_closed) {
        final wf = await _econn.readFrame(maxSessionFrame);
        if (wf.msgType == msgScreenFrame) {
          try {
            final frame = unpackScreenFrame(wf.payload);
            _latestImageBytes = frame.imageBytes;
            _remoteWidth = frame.width;
            _remoteHeight = frame.height;
            _desktopStatusError = '';
            _framesInWindow++;
            final elapsedMs = DateTime.now()
                .difference(_fpsWindowStart)
                .inMilliseconds;
            if (elapsedMs >= 1000) {
              _currentFps = (_framesInWindow * 1000.0) / elapsedMs;
              _framesInWindow = 0;
              _fpsWindowStart = DateTime.now();
            }
            unawaited(
              _econn
                  .writeJson({
                    'type': 'desktop.ack',
                    'payload': {'seq': frame.seq},
                  })
                  .catchError((_) {}),
            );
            _safeNotify();
          } catch (_) {}
          continue;
        }

        if (wf.msgType != msgJson) continue;
        final decoded = jsonDecode(utf8.decode(wf.payload));
        if (decoded is! Map<String, dynamic>) continue;

        final type = (decoded['type'] ?? '').toString();
        final reqId = (decoded['reqId'] ?? '').toString();
        final payload = (decoded['payload'] is Map<String, dynamic>)
            ? (decoded['payload'] as Map<String, dynamic>)
            : <String, dynamic>{};

        if (type == 'pong') {
          final ts = (payload['ts'] is num) ? (payload['ts'] as num).toInt() : 0;
          if (ts > 0) {
            _latencyMs = (DateTime.now().millisecondsSinceEpoch - ts).clamp(
              1,
              9999,
            );
            _safeNotify();
          }
          continue;
        }

        if (type == 'desktop.status') {
          if (payload['ok'] == false) {
            _desktopStatusError = (payload['error'] ?? '远端画面采集异常').toString();
          } else {
            _desktopStatusError = '';
          }
          _safeNotify();
          continue;
        }

        if (type == 'host.updateCaps') {
          hostInfo['viewOnly'] = payload['viewOnly'] == true;
          if (payload['capabilities'] is Map) {
            hostInfo['capabilities'] = payload['capabilities'];
          }
          _safeNotify();
          continue;
        }

        if (type == 'host.kick') {
          final msg = (payload['message'] ?? '').toString().trim();
          reason = msg.isNotEmpty ? msg : '被控端已主动断开连接';
          break;
        }

        if (type == 'term.data') {
          final data = (payload['data'] ?? '').toString();
          if (data.isNotEmpty) {
            final combined = _terminalOutput + data;
            _terminalOutput = combined.length > _maxTerminalChars
                ? combined.substring(combined.length - _maxTerminalChars)
                : combined;
            _safeNotify();
          }
          continue;
        }

        if (type == 'fs.downloadChunk') {
          final dlKey = _resolveDownloadKey(reqId, payload);
          final dl = _pendingDownloads[dlKey];
          if (dl != null) {
            final name = (payload['name'] ?? '').toString();
            if (name.isNotEmpty) dl.name = name;
            final chunk = decodeBase64Nullable(payload['dataB64']);
            if (chunk != null) {
              if (dl.totalBytes + chunk.length > maxFileBytes) {
                _pendingDownloads.remove(dlKey);
                if (!dl.completer.isCompleted) {
                  dl.completer.completeError(
                    StateError('下载文件超过 50 MB 安全内存上限'),
                  );
                }
              } else {
                dl.totalBytes += chunk.length;
                dl.builder.add(chunk);
              }
            }
          }
          continue;
        }

        if (type == 'fs.downloadEnd') {
          final dlKey = _resolveDownloadKey(reqId, payload);
          final dl = _pendingDownloads.remove(dlKey);
          if (dl != null && !dl.completer.isCompleted) {
            dl.completer.complete((
              name: (payload['name'] ?? dl.name).toString(),
              bytes: dl.builder.takeBytes(),
              sha256: (payload['sha256'] ?? '').toString().toLowerCase(),
            ));
          }
          continue;
        }

        if (type == 'fs.error') {
          final dlKey = _resolveDownloadKey(reqId, payload);
          if (_pendingDownloads.containsKey(dlKey)) {
            final dl = _pendingDownloads.remove(dlKey)!;
            if (!dl.completer.isCompleted) {
              dl.completer.completeError(
                StateError((payload['message'] ?? '文件传输失败').toString()),
              );
            }
            continue;
          }
        }

        if (reqId.isNotEmpty && _pendingReq.containsKey(reqId)) {
          final waiter = _pendingReq.remove(reqId)!;
          if (!waiter.isCompleted) {
            if (type == 'fs.error') {
              waiter.completeError(
                StateError((payload['message'] ?? '远端文件操作失败').toString()),
              );
            } else {
              waiter.complete(decoded);
            }
          }
        }
      }
    } catch (_) {
    } finally {
      await close(reason: reason, notifyPeer: false);
    }
  }

  void _safeNotify() {
    if (!_closed) {
      notifyListeners();
    }
  }

  Future<void> _sendQuiet(Map<String, dynamic> msg) async {
    if (_closed) return;
    try {
      await _econn.writeJson(msg);
    } catch (_) {}
  }

  Future<void> sendPing() {
    return _sendQuiet({
      'type': 'ping',
      'payload': {'ts': DateTime.now().millisecondsSinceEpoch},
    });
  }

  Future<void> sendMouse({
    required String op,
    required double nx,
    required double ny,
    String button = 'left',
    double deltaY = 0,
  }) async {
    if (_closed || viewOnly) return;
    await _sendQuiet({
      'type': 'input.mouse',
      'payload': {
        'op': op,
        'nx': nx.clamp(0.0, 1.0),
        'ny': ny.clamp(0.0, 1.0),
        'button': button,
        if (deltaY != 0) 'deltaY': deltaY,
      },
    });
  }

  Future<void> sendKey({
    String op = 'press',
    required String key,
    String text = '',
  }) async {
    if (_closed || viewOnly) return;
    await _sendQuiet({
      'type': 'input.key',
      'payload': {'op': op, 'key': key, 'text': text},
    });
  }

  Future<void> sendText(String text) async {
    if (_closed || viewOnly || text.isEmpty) return;
    await _sendQuiet({
      'type': 'input.text',
      'payload': {'text': text},
    });
  }

  Future<void> sendShortcut(String action) async {
    if (_closed || viewOnly) return;
    await _sendQuiet({
      'type': 'input.shortcut',
      'payload': {'action': action},
    });
  }

  Future<void> sendClipboard(String text) async {
    if (_closed || viewOnly) return;
    await _sendQuiet({
      'type': 'clipboard.set',
      'reqId': 'clip-${randomHex(4)}',
      'payload': {'text': text},
    });
  }

  Future<void> setStreamConfig({required int fps, required int quality}) async {
    await _sendQuiet({
      'type': 'desktop.config',
      'payload': {'fps': fps, 'quality': quality},
    });
  }

  Future<void> resumeDesktop() async {
    await _sendQuiet({
      'type': 'desktop.resume',
      'payload': <String, dynamic>{},
    });
  }

  Future<void> requestKeyframe() async {
    await resumeDesktop();
    await _sendQuiet({
      'type': 'desktop.keyframe',
      'payload': <String, dynamic>{},
    });
  }

  Future<Map<String, dynamic>> _requestJson(
    String type,
    Map<String, dynamic> payload, {
    Duration timeout = const Duration(seconds: 20),
  }) async {
    final reqId = 'req-${randomHex(6)}';
    final completer = Completer<Map<String, dynamic>>();
    _pendingReq[reqId] = completer;
    try {
      await _econn.writeJson({
        'type': type,
        'reqId': reqId,
        'payload': payload,
      });
      return await completer.future.timeout(timeout);
    } finally {
      _pendingReq.remove(reqId);
    }
  }

  Future<({String path, List<RemoteFileEntry> entries})> listFiles([
    String path = '/',
  ]) async {
    final res = await _requestJson('fs.list', {'path': path});
    final payload = (res['payload'] is Map<String, dynamic>)
        ? (res['payload'] as Map<String, dynamic>)
        : <String, dynamic>{};
    final currentPath = (payload['path'] ?? '/').toString();
    final entries = <RemoteFileEntry>[];
    if (payload['entries'] is List) {
      for (final item in (payload['entries'] as List)) {
        if (item is Map<String, dynamic>) {
          entries.add(RemoteFileEntry.fromJson(item));
        }
      }
    }
    return (path: currentPath, entries: entries);
  }

  Future<void> mkdirRemote(String path) async {
    await _requestJson('fs.mkdir', {'path': path});
  }

  Future<void> deleteRemote(String path) async {
    await _requestJson('fs.delete', {'path': path});
  }

  Future<String> uploadFileBytes({
    required String remoteDir,
    required String fileName,
    required Uint8List bytes,
  }) async {
    if (bytes.length > maxFileBytes) {
      throw ArgumentError('上传文件超过 50 MB 上限');
    }
    final tid = 'up-${randomHex(6)}';
    await _requestJson('fs.uploadStart', {
      'transferId': tid,
      'dir': remoteDir,
      'name': fileName,
      'size': bytes.length,
    });

    var chunkIdx = 0;
    for (var off = 0; off < bytes.length; off += fileChunkBytes) {
      final end = (off + fileChunkBytes < bytes.length)
          ? off + fileChunkBytes
          : bytes.length;
      final slice = Uint8List.sublistView(bytes, off, end);
      await _econn.writeJson({
        'type': 'fs.uploadChunk',
        'payload': {
          'transferId': tid,
          'dataB64': base64Encode(slice),
        },
      });
      chunkIdx++;
      if (chunkIdx % 8 == 0) {
        await Future<void>.delayed(Duration.zero);
      }
    }

    final expectedSha = await sha256Hex(bytes);
    final done = await _requestJson(
      'fs.uploadEnd',
      {
        'transferId': tid,
        'sha256': expectedSha,
      },
      timeout: const Duration(seconds: 40),
    );
    final payload = (done['payload'] is Map<String, dynamic>)
        ? (done['payload'] as Map<String, dynamic>)
        : <String, dynamic>{};
    return (payload['path'] ?? '$remoteDir/$fileName').toString();
  }

  Future<({String name, Uint8List bytes, String sha256})> downloadFileBytes(
    String remotePath,
  ) async {
    final reqId = 'dl-${randomHex(6)}';
    final completer =
        Completer<({String name, Uint8List bytes, String sha256})>();
    _pendingDownloads[reqId] = _DownloadWaiter(completer);
    try {
      await _econn.writeJson({
        'type': 'fs.download',
        'reqId': reqId,
        'payload': {'path': remotePath},
      });
      final result = await completer.future.timeout(
        const Duration(seconds: 45),
      );
      final actualSha = await sha256Hex(result.bytes);
      if (result.sha256.isNotEmpty && actualSha != result.sha256) {
        throw StateError('下载文件 SHA-256 完整性校验失败');
      }
      return result;
    } finally {
      _pendingDownloads.remove(reqId);
    }
  }

  Future<File> downloadFileToLocalDir(
    String remotePath,
    String localDirPath,
  ) async {
    final dl = await downloadFileBytes(remotePath);
    final dir = Directory(localDirPath);
    if (!await dir.exists()) {
      await dir.create(recursive: true);
    }
    final safeName = dl.name.replaceAll(RegExp(r'[\\/:*?"<>|]'), '_');
    final outFile = File('${dir.path}/$safeName');
    await outFile.writeAsBytes(dl.bytes);
    return outFile;
  }

  Future<void> openTerminal([String termId = 'default']) async {
    await _sendQuiet({
      'type': 'term.open',
      'payload': {'termId': termId},
    });
  }

  Future<void> sendTerminalInput(
    String input, {
    String termId = 'default',
  }) async {
    if (_closed || input.isEmpty) return;
    await _sendQuiet({
      'type': 'term.input',
      'payload': {'termId': termId, 'data': input},
    });
  }

  void clearTerminalBuffer() {
    _terminalOutput = '';
    _safeNotify();
  }

  Future<void> close({
    String reason = '已主动断开远程连接',
    bool notifyPeer = true,
  }) async {
    if (_closed) return;
    _closed = true;
    _closedReason = reason;
    _pingTimer?.cancel();

    for (final c in _pendingReq.values) {
      if (!c.isCompleted) c.completeError(StateError(reason));
    }
    _pendingReq.clear();
    for (final d in _pendingDownloads.values) {
      if (!d.completer.isCompleted) d.completer.completeError(StateError(reason));
    }
    _pendingDownloads.clear();

    if (notifyPeer) {
      try {
        await _econn.writeJson({
          'type': 'session.bye',
          'payload': <String, dynamic>{},
        });
      } catch (_) {}
    }
    await _econn.close();
    notifyListeners();
  }
}
