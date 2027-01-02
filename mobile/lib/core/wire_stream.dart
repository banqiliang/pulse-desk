import 'dart:async';
import 'dart:collection';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

const int maxSignalingFrame = 64 * 1024;
const int maxSessionFrame = 8 * 1024 * 1024;

const int msgJson = 0x01;
const int msgScreenFrame = 0x57;
const int msgTunnelData = 0x54;

const int screenMagic = 0x57;
const int screenHeaderBytes = 16;
const int screenMaxPayload = 7 * 1024 * 1024;
const int screenMaxDim = 16384;
const int frameTypeJpeg = 0x01;
const int frameTypePng = 0x02;
const int flagKeyframe = 0x01;

const int maxFileBytes = 50 * 1024 * 1024;
const int fileChunkBytes = 32 * 1024;

const String accessCodeAlphabet = 'ABCDEFGHJKMNPQRSTUVWXYZ23456789';

const String appVersion = String.fromEnvironment(
  'PULSEDESK_VERSION',
  defaultValue: '1.2.1',
);

const String defaultCnServer = String.fromEnvironment(
  'PULSEDESK_CN_SERVER',
  defaultValue: '1.15.248.178:21116',
);

const String defaultCnRelay = String.fromEnvironment(
  'PULSEDESK_CN_RELAY',
  defaultValue: '1.15.248.178:21117',
);

const String defaultCnKey = String.fromEnvironment(
  'PULSEDESK_CN_KEY',
  defaultValue: 'fg/JvaA5SUXjfIwWeW6qH83PDs//5vTiB6nZPHU1KUw=',
);

const String defaultGlobalServer = String.fromEnvironment(
  'PULSEDESK_GLOBAL_SERVER',
  defaultValue: 'https://pulsedesk-global-yyl5aq42ua-uw.a.run.app',
);

const String defaultGlobalKey = String.fromEnvironment(
  'PULSEDESK_GLOBAL_KEY',
  defaultValue: '',
);

final Random _secureRng = Random.secure();

Uint8List randomBytes(int length) {
  final out = Uint8List(length);
  for (var i = 0; i < length; i++) {
    out[i] = _secureRng.nextInt(256);
  }
  return out;
}

String randomHex(int byteLength) {
  final bytes = randomBytes(byteLength);
  final sb = StringBuffer();
  for (final b in bytes) {
    sb.write(b.toRadixString(16).padLeft(2, '0'));
  }
  return sb.toString();
}

String bytesToHex(List<int> bytes) {
  final sb = StringBuffer();
  for (final b in bytes) {
    sb.write(b.toRadixString(16).padLeft(2, '0'));
  }
  return sb.toString();
}

String generateDeviceId9() {
  final first = 1 + _secureRng.nextInt(9);
  final sb = StringBuffer()..write(first);
  for (var i = 1; i < 9; i++) {
    sb.write(_secureRng.nextInt(10));
  }
  return sb.toString();
}

String generatePass6() {
  final sb = StringBuffer();
  for (var i = 0; i < 6; i++) {
    sb.write(accessCodeAlphabet[_secureRng.nextInt(accessCodeAlphabet.length)]);
  }
  return sb.toString();
}

String normalizeId(String raw) {
  final sb = StringBuffer();
  for (final codeUnit in raw.runes) {
    if (codeUnit >= 0x30 && codeUnit <= 0x39) {
      sb.writeCharCode(codeUnit);
      if (sb.length >= 9) {
        break;
      }
    }
  }
  return sb.toString();
}

String formatId(String raw) {
  final d = normalizeId(raw);
  if (d.length <= 3) return d;
  if (d.length <= 6) return '${d.substring(0, 3)} ${d.substring(3)}';
  return '${d.substring(0, 3)} ${d.substring(3, 6)} ${d.substring(6)}';
}

bool isWebSocketEndpoint(String raw) {
  final s = raw.trim().toLowerCase();
  return s.startsWith('ws://') ||
      s.startsWith('wss://') ||
      s.startsWith('http://') ||
      s.startsWith('https://');
}

String resolveWsEndpoint(String rawAddr, String defaultPath) {
  final s = rawAddr.trim();
  if (s.isEmpty) {
    throw ArgumentError('WebSocket 服务器地址为空');
  }
  final uri = Uri.parse(s);
  String scheme;
  switch (uri.scheme.toLowerCase()) {
    case 'https':
    case 'wss':
      scheme = 'wss';
      break;
    case 'http':
    case 'ws':
      scheme = 'ws';
      break;
    default:
      throw ArgumentError('不支持的 WebSocket 协议: ${uri.scheme}');
  }
  if (uri.host.isEmpty) {
    throw ArgumentError('缺少 WebSocket 主机名');
  }
  var path = uri.path;
  if (path.isEmpty || path == '/') {
    path = defaultPath.startsWith('/') ? defaultPath : '/$defaultPath';
  }
  return uri.replace(scheme: scheme, path: path).toString();
}

String resolveHttpEndpoint(String rawAddr, String targetPath) {
  final s = rawAddr.trim();
  if (s.isEmpty) {
    throw ArgumentError('HTTP 服务器地址为空');
  }
  final uri = Uri.parse(s);
  String scheme;
  switch (uri.scheme.toLowerCase()) {
    case 'https':
    case 'wss':
      scheme = 'https';
      break;
    case 'http':
    case 'ws':
      scheme = 'http';
      break;
    default:
      throw ArgumentError('不支持的 HTTP 协议: ${uri.scheme}');
  }
  if (uri.host.isEmpty) {
    throw ArgumentError('缺少 HTTP 主机名');
  }
  final path = targetPath.startsWith('/') ? targetPath : '/$targetPath';
  return uri
      .replace(scheme: scheme, path: path, queryParameters: null, query: '')
      .toString();
}

({String host, int port})? parseServerHostPort(String raw, int defaultPort) {
  var s = raw.trim();
  if (s.isEmpty) return null;
  for (final prefix in ['tcp://', 'http://', 'https://']) {
    if (s.toLowerCase().startsWith(prefix)) {
      s = s.substring(prefix.length);
    }
  }
  final slashIdx = s.indexOf('/');
  if (slashIdx >= 0) {
    s = s.substring(0, slashIdx);
  }
  if (s.isEmpty) return null;

  if (s.startsWith('[')) {
    final endBracket = s.indexOf(']');
    if (endBracket > 1) {
      final host = s.substring(1, endBracket);
      if (endBracket + 1 < s.length && s[endBracket + 1] == ':') {
        final p = int.tryParse(s.substring(endBracket + 2));
        if (p != null && p > 0 && p <= 65535) {
          return (host: host, port: p);
        }
      }
      return (host: host, port: defaultPort);
    }
  }

  final lastColon = s.lastIndexOf(':');
  if (lastColon > 0 && s.indexOf(':') == lastColon) {
    final host = s.substring(0, lastColon).trim();
    final p = int.tryParse(s.substring(lastColon + 1).trim());
    if (host.isNotEmpty && p != null && p > 0 && p <= 65535) {
      return (host: host, port: p);
    }
  }
  return (host: s, port: defaultPort);
}

class UnpackedScreenFrame {
  final int frameType;
  final int width;
  final int height;
  final int seq;
  final Uint8List imageBytes;

  const UnpackedScreenFrame({
    required this.frameType,
    required this.width,
    required this.height,
    required this.seq,
    required this.imageBytes,
  });
}

Uint8List packScreenFrame({
  required int frameType,
  int screenId = 0,
  int flags = flagKeyframe,
  required int width,
  required int height,
  required int seq,
  required Uint8List payload,
}) {
  final w = width.clamp(1, screenMaxDim);
  final h = height.clamp(1, screenMaxDim);
  final out = Uint8List(screenHeaderBytes + payload.length);
  final bd = ByteData.sublistView(out);
  out[0] = screenMagic;
  out[1] = frameType;
  out[2] = screenId;
  out[3] = flags;
  bd.setUint16(4, w, Endian.little);
  bd.setUint16(6, h, Endian.little);
  bd.setUint32(8, seq & 0xFFFFFFFF, Endian.little);
  bd.setUint32(12, payload.length, Endian.little);
  out.setRange(screenHeaderBytes, out.length, payload);
  return out;
}

UnpackedScreenFrame unpackScreenFrame(Uint8List data) {
  if (data.length < screenHeaderBytes) {
    throw const FormatException('屏幕帧头部长度不足');
  }
  if (data[0] != screenMagic) {
    throw const FormatException('屏幕帧魔数无效');
  }
  final frameType = data[1];
  if (frameType != frameTypeJpeg && frameType != frameTypePng) {
    throw FormatException('不支持的图像帧格式: $frameType');
  }
  final bd = ByteData.sublistView(data);
  final width = bd.getUint16(4, Endian.little);
  final height = bd.getUint16(6, Endian.little);
  final seq = bd.getUint32(8, Endian.little);
  final pLen = bd.getUint32(12, Endian.little);
  if (width < 1 ||
      width > screenMaxDim ||
      height < 1 ||
      height > screenMaxDim ||
      pLen > screenMaxPayload ||
      data.length != screenHeaderBytes + pLen) {
    throw const FormatException('屏幕帧尺寸或负载长度异常');
  }
  return UnpackedScreenFrame(
    frameType: frameType,
    width: width,
    height: height,
    seq: seq,
    imageBytes: Uint8List.sublistView(data, screenHeaderBytes),
  );
}

class WireFrame {
  final int msgType;
  final Uint8List payload;

  const WireFrame(this.msgType, this.payload);
}

/// Unified stream-oriented byte connection over either raw TCP [Socket]
/// (Mainland VPS / LAN direct) or [WebSocket] (`ws://` / `wss://` Google Cloud).
class ByteStreamConn {
  final String remoteLabel;
  final String peerIp;
  final Future<void> Function(Uint8List data) _writer;
  final Future<void> Function() _closer;

  final Queue<Uint8List> _chunks = Queue<Uint8List>();
  int _headOffset = 0;
  int _bufferedBytes = 0;
  bool _eof = false;
  bool _closed = false;
  Object? _error;
  Completer<void>? _waiter;
  Future<void> _readChain = Future<void>.value();
  Future<void> _writeChain = Future<void>.value();

  ByteStreamConn._({
    required this.remoteLabel,
    required this.peerIp,
    required this._writer,
    required this._closer,
  });

  factory ByteStreamConn.fromSocket(Socket socket) {
    String remote;
    String ip = '';
    try {
      ip = socket.remoteAddress.address;
      remote = '$ip:${socket.remotePort}';
    } catch (_) {
      remote = 'tcp-peer';
    }
    try {
      socket.setOption(SocketOption.tcpNoDelay, true);
    } catch (_) {}

    late final ByteStreamConn conn;
    StreamSubscription<Uint8List>? sub;

    conn = ByteStreamConn._(
      remoteLabel: remote,
      peerIp: ip,
      writer: (Uint8List data) async {
        socket.add(data);
        await socket.flush();
      },
      closer: () async {
        await sub?.cancel();
        try {
          socket.destroy();
        } catch (_) {}
      },
    );

    sub = socket.listen(
      (Uint8List chunk) {
        if (chunk.isNotEmpty) {
          conn._onChunk(Uint8List.fromList(chunk));
        }
      },
      onError: (Object err, StackTrace _) {
        conn._onError(err);
      },
      onDone: () {
        conn._onDone();
      },
      cancelOnError: true,
    );

    return conn;
  }

  factory ByteStreamConn.fromWebSocket(WebSocket ws, {String label = 'ws-peer'}) {
    ws.pingInterval = const Duration(seconds: 20);
    late final ByteStreamConn conn;
    StreamSubscription<dynamic>? sub;

    conn = ByteStreamConn._(
      remoteLabel: label,
      peerIp: '',
      writer: (Uint8List data) async {
        const chunkCap = 64 * 1024;
        var offset = 0;
        while (offset < data.length) {
          final end = (offset + chunkCap < data.length)
              ? offset + chunkCap
              : data.length;
          ws.add(Uint8List.fromList(Uint8List.sublistView(data, offset, end)));
          offset = end;
        }
      },
      closer: () async {
        await sub?.cancel();
        try {
          await ws.close();
        } catch (_) {}
      },
    );

    sub = ws.listen(
      (dynamic event) {
        if (event is Uint8List) {
          if (event.isNotEmpty) {
            conn._onChunk(Uint8List.fromList(event));
          }
        } else if (event is List<int>) {
          if (event.isNotEmpty) {
            conn._onChunk(Uint8List.fromList(event));
          }
        } else if (event is String) {
          final bytes = Uint8List.fromList(utf8.encode(event));
          if (bytes.isNotEmpty) {
            conn._onChunk(bytes);
          }
        }
      },
      onError: (Object err, StackTrace _) {
        conn._onError(err);
      },
      onDone: () {
        conn._onDone();
      },
      cancelOnError: true,
    );

    return conn;
  }

  static Future<ByteStreamConn> connectTcp(
    String host,
    int port, {
    Duration timeout = const Duration(seconds: 6),
  }) async {
    final sock = await Socket.connect(host, port, timeout: timeout);
    return ByteStreamConn.fromSocket(sock);
  }

  static Future<ByteStreamConn> connectWebSocket(
    String wsUrl, {
    Duration timeout = const Duration(seconds: 8),
  }) async {
    var timedOut = false;
    final wsFuture = WebSocket.connect(wsUrl);
    try {
      final ws = await wsFuture.timeout(timeout);
      return ByteStreamConn.fromWebSocket(ws, label: wsUrl);
    } on TimeoutException {
      timedOut = true;
      unawaited(
        wsFuture.then((ws) {
          if (timedOut) {
            ws.close().catchError((_) {});
          }
        }, onError: (_) {}),
      );
      rethrow;
    }
  }

  bool get isClosed => _closed || _eof;

  void _wakeWaiter() {
    final w = _waiter;
    _waiter = null;
    if (w != null && !w.isCompleted) {
      w.complete();
    }
  }

  void _onChunk(Uint8List data) {
    if (_closed) return;
    _chunks.addLast(data);
    _bufferedBytes += data.length;
    _wakeWaiter();
  }

  void _onError(Object err) {
    _error ??= err;
    _eof = true;
    _wakeWaiter();
  }

  void _onDone() {
    _eof = true;
    _wakeWaiter();
  }

  Future<T> _serializedRead<T>(Future<T> Function() op) {
    final completer = Completer<T>();
    _readChain = _readChain.then((_) async {
      try {
        completer.complete(await op());
      } catch (e, st) {
        completer.completeError(e, st);
      }
    });
    return completer.future;
  }

  Future<void> _serializedWrite(Future<void> Function() op) {
    final completer = Completer<void>();
    _writeChain = _writeChain.then((_) async {
      try {
        await op();
        completer.complete();
      } catch (e, st) {
        completer.completeError(e, st);
      }
    });
    return completer.future;
  }

  Future<Uint8List> readExact(int length, {Duration? timeout}) {
    if (length == 0) return Future<Uint8List>.value(Uint8List(0));
    return _serializedRead(() async {
      final deadline = timeout != null ? DateTime.now().add(timeout) : null;
      while (_bufferedBytes < length) {
        if (_closed) {
          throw const SocketException('连接已关闭');
        }
        if (_error != null) {
          throw SocketException('连接异常: $_error');
        }
        if (_eof) {
          throw const SocketException('对端已关闭连接 (EOF)');
        }
        final waiter = Completer<void>();
        _waiter = waiter;
        try {
          if (deadline != null) {
            final rem = deadline.difference(DateTime.now());
            if (rem <= Duration.zero) {
              throw TimeoutException('读取数据超时');
            }
            await waiter.future.timeout(
              rem,
              onTimeout: () => throw TimeoutException('读取数据超时'),
            );
          } else {
            await waiter.future;
          }
        } finally {
          if (_waiter == waiter) {
            _waiter = null;
          }
        }
      }

      final out = Uint8List(length);
      var written = 0;
      while (written < length) {
        final head = _chunks.first;
        final avail = head.length - _headOffset;
        final take = (length - written < avail) ? (length - written) : avail;
        out.setRange(written, written + take, head, _headOffset);
        written += take;
        _headOffset += take;
        _bufferedBytes -= take;
        if (_headOffset >= head.length) {
          _chunks.removeFirst();
          _headOffset = 0;
        }
      }
      return out;
    });
  }

  Future<WireFrame> readFrame(int maxPayloadBytes, {Duration? timeout}) async {
    final lenBytes = await readExact(4, timeout: timeout);
    final total = ByteData.sublistView(lenBytes).getUint32(0, Endian.big);
    if (total < 1 || total > maxPayloadBytes + 1) {
      throw FormatException('帧长度非法: $total (上限 ${maxPayloadBytes + 1})');
    }
    final body = await readExact(total, timeout: timeout);
    return WireFrame(
      body[0],
      Uint8List.sublistView(body, 1),
    );
  }

  Future<Map<String, dynamic>> readJsonFrame(
    int maxPayloadBytes, {
    Duration? timeout,
  }) async {
    final frame = await readFrame(maxPayloadBytes, timeout: timeout);
    if (frame.msgType != msgJson) {
      throw FormatException('期望 JSON 控制帧，收到类型 ${frame.msgType}');
    }
    final decoded = jsonDecode(utf8.decode(frame.payload));
    if (decoded is Map<String, dynamic>) {
      return decoded;
    }
    throw const FormatException('JSON 顶层结构不是对象');
  }

  Future<void> writeRaw(Uint8List data, {Duration? timeout}) {
    return _serializedWrite(() async {
      if (_closed) {
        throw const SocketException('连接已关闭');
      }
      final fut = _writer(data);
      if (timeout != null) {
        await fut.timeout(timeout);
      } else {
        await fut;
      }
    });
  }

  Future<void> writeFrame(
    int msgType,
    Uint8List payload, {
    Duration? timeout,
  }) {
    final total = 1 + payload.length;
    if (total > maxSessionFrame + 1) {
      throw ArgumentError('发送帧超出大小限制: $total');
    }
    final buf = Uint8List(4 + total);
    ByteData.sublistView(buf).setUint32(0, total, Endian.big);
    buf[4] = msgType;
    if (payload.isNotEmpty) {
      buf.setRange(5, buf.length, payload);
    }
    return writeRaw(buf, timeout: timeout);
  }

  Future<void> writeJsonFrame(
    Map<String, dynamic> obj, {
    Duration? timeout,
  }) {
    final raw = Uint8List.fromList(utf8.encode(jsonEncode(obj)));
    return writeFrame(msgJson, raw, timeout: timeout);
  }

  Future<void> close() async {
    if (_closed) return;
    _closed = true;
    _eof = true;
    _chunks.clear();
    _bufferedBytes = 0;
    _wakeWaiter();
    await _closer();
  }
}
