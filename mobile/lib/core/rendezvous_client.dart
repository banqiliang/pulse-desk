import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'e2ee_crypto.dart';
import 'geo_router.dart';
import 'wire_stream.dart';

class IncomingSessionPush {
  final String sessionUuid;
  final String mode;
  final String relayServer;
  final String fromIp;

  const IncomingSessionPush({
    required this.sessionUuid,
    required this.mode,
    required this.relayServer,
    required this.fromIp,
  });

  factory IncomingSessionPush.fromJson(Map<String, dynamic> json) {
    return IncomingSessionPush(
      sessionUuid: (json['sessionUuid'] ?? '').toString().trim(),
      mode: (json['mode'] ?? 'relay').toString().trim(),
      relayServer: (json['relayServer'] ?? '').toString().trim(),
      fromIp: (json['fromIp'] ?? '').toString().trim(),
    );
  }
}

class ConnectRes {
  final bool ok;
  final String code;
  final String error;
  final String mode;
  final List<String> directAddrs;
  final String relayServer;
  final String sessionUuid;

  const ConnectRes({
    required this.ok,
    this.code = '',
    this.error = '',
    this.mode = 'relay',
    this.directAddrs = const [],
    this.relayServer = '',
    this.sessionUuid = '',
  });

  factory ConnectRes.fromJson(Map<String, dynamic> json) {
    final addrs = <String>[];
    if (json['directAddrs'] is List) {
      for (final a in (json['directAddrs'] as List)) {
        final s = (a ?? '').toString().trim();
        if (s.isNotEmpty) addrs.add(s);
      }
    }
    return ConnectRes(
      ok: json['ok'] == true,
      code: (json['code'] ?? '').toString().trim(),
      error: (json['error'] ?? '').toString().trim(),
      mode: (json['mode'] ?? 'relay').toString().trim(),
      directAddrs: addrs,
      relayServer: (json['relayServer'] ?? '').toString().trim(),
      sessionUuid: (json['sessionUuid'] ?? '').toString().trim(),
    );
  }
}

Future<List<String>> localLanIps() async {
  final out = <String>[];
  final seen = <String>{};
  try {
    final interfaces = await NetworkInterface.list(
      includeLoopback: false,
      type: InternetAddressType.IPv4,
    );
    for (final iface in interfaces) {
      for (final addr in iface.addresses) {
        final s = addr.address.trim();
        if (s.isNotEmpty && seen.add(s)) {
          out.add(s);
        }
      }
    }
  } catch (_) {}
  if (out.isEmpty) {
    out.add('127.0.0.1');
  }
  return out;
}

String resolveRelayAddr({
  required String relayFromServer,
  required String configuredRelay,
  required String idServer,
}) {
  final cfgRel = configuredRelay.trim();
  final srvRel = relayFromServer.trim();
  final idSrv = idServer.trim();

  if (cfgRel.isNotEmpty) {
    if (isWebSocketEndpoint(cfgRel)) {
      return resolveWsEndpoint(cfgRel, '/ws/hbbr');
    }
    final hp = parseServerHostPort(cfgRel, 21117);
    if (hp != null) return '${hp.host}:${hp.port}';
  }
  if (srvRel.isNotEmpty && isWebSocketEndpoint(srvRel)) {
    if (isWebSocketEndpoint(idSrv)) {
      final idHost = Uri.tryParse(idSrv)?.host.toLowerCase() ?? '';
      final relHost = Uri.tryParse(srvRel)?.host.toLowerCase() ?? '';
      if (idHost.isNotEmpty && relHost != idHost) {
        return resolveWsEndpoint(idSrv, '/ws/hbbr');
      }
    }
    return resolveWsEndpoint(srvRel, '/ws/hbbr');
  }
  if (isWebSocketEndpoint(idSrv)) {
    return resolveWsEndpoint(idSrv, '/ws/hbbr');
  }

  final idHp = parseServerHostPort(idSrv, 21116);
  final idHost = idHp?.host ?? '';

  if (srvRel.isNotEmpty) {
    final rHp = parseServerHostPort(srvRel, 21117);
    if (rHp != null) {
      var h = rHp.host;
      final relayIp = InternetAddress.tryParse(h);
      final idIp = InternetAddress.tryParse(idHost);
      final idIsPublicOrHostname =
          idHost.isNotEmpty &&
          (idIp == null || (!idIp.isLoopback && !idIp.isLinkLocal));
      final relayUnusable =
          h.isEmpty ||
          h == '0.0.0.0' ||
          h == '::' ||
          (relayIp != null &&
              (relayIp.isLoopback ||
                  (relayIp.type == InternetAddressType.IPv4 &&
                      (relayIp.rawAddress[0] == 10 ||
                          relayIp.rawAddress[0] == 127 ||
                          (relayIp.rawAddress[0] == 192 &&
                              relayIp.rawAddress[1] == 168) ||
                          (relayIp.rawAddress[0] == 172 &&
                              relayIp.rawAddress[1] >= 16 &&
                              relayIp.rawAddress[1] <= 31)))) &&
              idIsPublicOrHostname);
      if (relayUnusable && idHost.isNotEmpty) {
        h = idHost;
      }
      return '$h:${rHp.port}';
    }
  }
  if (idHost.isNotEmpty) {
    return '$idHost:21117';
  }
  return '127.0.0.1:21117';
}

Future<ByteStreamConn> dialRendezvousStream(
  String server, {
  Duration timeout = const Duration(seconds: 8),
}) async {
  if (isWebSocketEndpoint(server)) {
    final wsUrl = resolveWsEndpoint(server, '/ws/hbbs');
    return ByteStreamConn.connectWebSocket(wsUrl, timeout: timeout);
  }
  final hp = parseServerHostPort(server, 21116);
  if (hp == null || hp.host.isEmpty) {
    throw ArgumentError('信令服务器地址为空');
  }
  return ByteStreamConn.connectTcp(hp.host, hp.port, timeout: timeout);
}

Future<ByteStreamConn> dialRelayAndJoin({
  required String relayAddr,
  required String serverKey,
  required String sessionUuid,
}) async {
  ByteStreamConn conn;
  if (isWebSocketEndpoint(relayAddr)) {
    final wsUrl = resolveWsEndpoint(relayAddr, '/ws/hbbr');
    conn = await ByteStreamConn.connectWebSocket(
      wsUrl,
      timeout: const Duration(seconds: 8),
    );
  } else {
    final hp = parseServerHostPort(relayAddr, 21117);
    if (hp == null || hp.host.isEmpty) {
      throw ArgumentError('中继服务器地址无效: $relayAddr');
    }
    conn = await ByteStreamConn.connectTcp(
      hp.host,
      hp.port,
      timeout: const Duration(seconds: 6),
    );
  }

  try {
    await conn.writeJsonFrame(
      {
        'serverKey': serverKey.trim(),
        'sessionUuid': sessionUuid,
      },
      timeout: const Duration(seconds: 5),
    );
    final ack = await conn.readExact(1, timeout: const Duration(seconds: 15));
    if (ack[0] != 0x01) {
      throw StateError('中继服务器返回异常配对响应: ${ack[0]}');
    }
    return conn;
  } catch (_) {
    await conn.close();
    rethrow;
  }
}

Future<ConnectRes> requestConnectOneShot({
  required ServerEndpoint endpoint,
  required String targetId,
  required bool forceRelay,
}) async {
  final conn = await dialRendezvousStream(
    endpoint.idServer,
    timeout: const Duration(seconds: 4),
  );
  try {
    await conn.writeJsonFrame(
      {
        'type': 'connect.request',
        'payload': {
          'targetId': normalizeId(targetId),
          'serverKey': endpoint.serverKey.trim(),
          'requesterNatType': 'unknown',
          'forceRelay': forceRelay,
        },
      },
      timeout: const Duration(seconds: 5),
    );
    final env = await conn.readJsonFrame(
      maxSignalingFrame,
      timeout: const Duration(seconds: 5),
    );
    if (env['type'] != 'connect.res' || env['payload'] is! Map<String, dynamic>) {
      throw StateError('备用节点返回无效信令响应');
    }
    final res = ConnectRes.fromJson(env['payload'] as Map<String, dynamic>);
    if (!res.ok) {
      throw ConnectResException(
        res,
        res.error.isNotEmpty ? res.error : '目标设备未在线',
      );
    }
    return res;
  } finally {
    await conn.close();
  }
}

class ConnectResException implements Exception {
  final ConnectRes response;
  final String message;

  const ConnectResException(this.response, this.message);

  @override
  String toString() => message;
}

class RendezvousClient {
  final DeviceIdentity identity;
  final int Function() directPortGetter;
  final void Function(IncomingSessionPush push)? onIncoming;
  final void Function(
    bool connected,
    String natType,
    Uint8List? signedCert,
    String errorMsg,
  )? onStatus;

  String _server = '';
  String _relay = '';
  String _key = '';
  ByteStreamConn? _conn;
  bool _connected = false;
  String _natType = 'unknown';
  Uint8List? _signedCert;
  String _lastError = '';
  int _generation = 0;

  Completer<List<bool>>? _pendingOnline;
  Completer<ConnectRes>? _pendingConnect;
  Future<void> _onlineChain = Future<void>.value();
  Future<void> _connectChain = Future<void>.value();

  RendezvousClient({
    required this.identity,
    required this.directPortGetter,
    this.onIncoming,
    this.onStatus,
  });

  bool get isConnected => _connected;
  String get server => _server;
  String get relay => _relay;
  String get key => _key;
  String get natType => _natType;
  String get lastError => _lastError;
  Uint8List? get signedCert => _signedCert;

  void _failPending(String reason) {
    final pOn = _pendingOnline;
    _pendingOnline = null;
    if (pOn != null && !pOn.isCompleted) {
      pOn.completeError(StateError(reason));
    }
    final pConn = _pendingConnect;
    _pendingConnect = null;
    if (pConn != null && !pConn.isCompleted) {
      pConn.completeError(StateError(reason));
    }
  }

  void start(String server, String relay, String key) {
    stop();
    _server = server.trim();
    _relay = relay.trim();
    _key = key.trim();
    _lastError = '';
    final gen = ++_generation;

    if (_server.isEmpty) {
      _setStatus(false, 'unknown', null, '未配置信令服务器地址');
      return;
    }

    unawaited(_runLoop(gen));
    if (!isWebSocketEndpoint(_server)) {
      unawaited(_runUdpHeartbeat(gen));
    }
  }

  void stop() {
    _generation++;
    final c = _conn;
    _conn = null;
    _connected = false;
    _failPending('信令客户端已停止');
    if (c != null) {
      unawaited(c.close());
    }
  }

  void _setStatus(
    bool connected,
    String natType,
    Uint8List? cert,
    String errMsg,
  ) {
    _connected = connected;
    if (natType.isNotEmpty) {
      _natType = natType;
    }
    if (cert != null) {
      _signedCert = cert;
    } else if (!connected) {
      _signedCert = null;
    }
    _lastError = errMsg;
    onStatus?.call(_connected, _natType, _signedCert, _lastError);
  }

  Future<void> _send(Map<String, dynamic> msg) async {
    final c = _conn;
    if (c == null || c.isClosed) {
      throw StateError('未连接到信令服务器');
    }
    await c.writeJsonFrame(msg, timeout: const Duration(seconds: 8));
  }

  Future<void> _runUdpHeartbeat(int gen) async {
    final hp = parseServerHostPort(_server, 21116);
    if (hp == null || hp.host.isEmpty) return;

    RawDatagramSocket? udp;
    try {
      udp = await RawDatagramSocket.bind(InternetAddress.anyIPv4, 0);
      Future<void> sendBeat() async {
        try {
          final addrs = await InternetAddress.lookup(hp.host);
          if (addrs.isEmpty || _generation != gen) return;
          final payload = utf8.encode(
            jsonEncode({
              'type': 'register',
              'id': identity.id,
              'key': _key,
            }),
          );
          udp?.send(payload, addrs.first, hp.port);
        } catch (_) {}
      }

      await sendBeat();
      while (_generation == gen) {
        await Future<void>.delayed(const Duration(seconds: 12));
        if (_generation != gen) return;
        await sendBeat();
      }
    } catch (_) {
    } finally {
      udp?.close();
    }
  }

  Future<void> _runLoop(int gen) async {
    while (_generation == gen) {
      final srv = _server;
      final key = _key;
      final nat = isWebSocketEndpoint(srv)
          ? (srv.toLowerCase().startsWith('wss') ||
                    srv.toLowerCase().startsWith('https')
                ? 'wss'
                : 'ws')
          : 'cone';

      ByteStreamConn? conn;
      try {
        conn = await dialRendezvousStream(srv);
      } catch (e) {
        if (_generation != gen) return;
        _setStatus(false, nat, null, '连接信令服务器失败: $e');
        await Future<void>.delayed(const Duration(seconds: 3));
        continue;
      }

      if (_generation != gen) {
        await conn.close();
        return;
      }

      try {
        final lanIps = await localLanIps();
        await conn.writeJsonFrame(
          {
            'type': 'peer.subscribe',
            'payload': {
              'id': identity.id,
              'uuid': identity.uuid,
              'pubKeyB64': identity.pubB64,
              'serverKey': key,
              'directPort': directPortGetter(),
              'lanAddrs': lanIps,
            },
          },
          timeout: const Duration(seconds: 6),
        );
      } catch (e) {
        await conn.close();
        if (_generation != gen) return;
        _setStatus(false, nat, null, '注册设备失败: $e');
        await Future<void>.delayed(const Duration(seconds: 3));
        continue;
      }

      _conn = conn;
      DateTime? subscribedAt;
      var wasSubscribed = false;
      final hbTimer = Timer.periodic(const Duration(seconds: 12), (_) {
        if (_generation != gen || _conn != conn) return;
        _send({'type': 'peer.heartbeat', 'payload': <String, dynamic>{}})
            .catchError((_) => unawaited(conn!.close()));
      });

      try {
        while (_generation == gen && !conn.isClosed) {
          final env = await conn.readJsonFrame(
            maxSignalingFrame,
            timeout: const Duration(seconds: 45),
          );
          final type = (env['type'] ?? '').toString();
          final payload = (env['payload'] is Map<String, dynamic>)
              ? (env['payload'] as Map<String, dynamic>)
              : <String, dynamic>{};

          switch (type) {
            case 'peer.subscribe.res':
              if (payload['ok'] == true) {
                subscribedAt = DateTime.now();
                wasSubscribed = true;
                final cert = decodeBase64Nullable(payload['signedCert']);
                _setStatus(true, nat, cert, '');
              } else {
                final err = (payload['error'] ?? '注册被拒绝').toString();
                _setStatus(false, nat, null, err);
                await conn.close();
              }
              break;

            case 'online.query.res':
              final waiter = _pendingOnline;
              if (waiter != null && !waiter.isCompleted) {
                if (payload['ok'] == true && payload['online'] is List) {
                  final list = (payload['online'] as List)
                      .map((e) => e == true)
                      .toList();
                  waiter.complete(list);
                } else {
                  waiter.completeError(
                    StateError((payload['error'] ?? '在线状态查询失败').toString()),
                  );
                }
              }
              break;

            case 'connect.res':
              final waiter = _pendingConnect;
              if (waiter != null && !waiter.isCompleted) {
                waiter.complete(ConnectRes.fromJson(payload));
              }
              break;

            case 'incoming.session':
              final push = IncomingSessionPush.fromJson(payload);
              if (push.sessionUuid.isNotEmpty) {
                onIncoming?.call(push);
              }
              break;
          }
        }
      } catch (_) {
        // Loop broke on read timeout or socket closure; reconnect below.
      } finally {
        hbTimer.cancel();
        _failPending('信令连接已断开');
        await conn.close();
        if (_conn == conn) {
          _conn = null;
        }
        _connected = false;
      }

      if (_generation != gen) return;
      final wasLongLived =
          subscribedAt != null &&
          DateTime.now().difference(subscribedAt) >=
              const Duration(seconds: 45);
      if (wasSubscribed) {
        _setStatus(false, nat, null, wasLongLived ? '' : '与信令服务器连接断开，正在重连...');
      }
      await Future<void>.delayed(
        wasLongLived
            ? const Duration(milliseconds: 250)
            : const Duration(seconds: 3),
      );
    }
  }

  Future<List<bool>> onlineQuery(List<String> ids) {
    if (ids.isEmpty) return Future<List<bool>>.value(const []);
    final completer = Completer<List<bool>>();
    _onlineChain = _onlineChain.then((_) async {
      final resWaiter = Completer<List<bool>>();
      _pendingOnline = resWaiter;
      try {
        await _send({
          'type': 'online.query',
          'payload': {
            'ids': ids,
            'serverKey': _key,
          },
        });
        completer.complete(
          await resWaiter.future.timeout(const Duration(seconds: 5)),
        );
      } catch (e, st) {
        completer.completeError(e, st);
      } finally {
        if (_pendingOnline == resWaiter) {
          _pendingOnline = null;
        }
      }
    });
    return completer.future;
  }

  Future<ConnectRes> requestConnect(String targetId, bool forceRelay) {
    final completer = Completer<ConnectRes>();
    _connectChain = _connectChain.then((_) async {
      final resWaiter = Completer<ConnectRes>();
      _pendingConnect = resWaiter;
      try {
        await _send({
          'type': 'connect.request',
          'payload': {
            'targetId': normalizeId(targetId),
            'serverKey': _key,
            'requesterNatType': _natType,
            'forceRelay': forceRelay,
          },
        });
        final res = await resWaiter.future.timeout(const Duration(seconds: 8));
        if (!res.ok) {
          throw ConnectResException(
            res,
            res.error.isNotEmpty ? res.error : '连接请求被拒绝',
          );
        }
        completer.complete(res);
      } catch (e, st) {
        completer.completeError(e, st);
      } finally {
        if (_pendingConnect == resWaiter) {
          _pendingConnect = null;
        }
      }
    });
    return completer.future;
  }
}
