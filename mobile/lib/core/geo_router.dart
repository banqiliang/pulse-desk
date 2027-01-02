import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'wire_stream.dart';

class FavoriteEntry {
  final String id;
  final String alias;

  const FavoriteEntry({required this.id, required this.alias});

  Map<String, dynamic> toJson() => {'id': id, 'alias': alias};

  factory FavoriteEntry.fromJson(Map<String, dynamic> json) {
    return FavoriteEntry(
      id: normalizeId((json['id'] ?? '').toString()),
      alias: (json['alias'] ?? '').toString().trim(),
    );
  }
}

class RecentEntry {
  final String id;
  final String mode;
  final String transport;
  final int timeMs;

  const RecentEntry({
    required this.id,
    required this.mode,
    required this.transport,
    required this.timeMs,
  });

  Map<String, dynamic> toJson() => {
    'id': id,
    'mode': mode,
    'transport': transport,
    'timeMs': timeMs,
  };

  factory RecentEntry.fromJson(Map<String, dynamic> json) {
    return RecentEntry(
      id: normalizeId((json['id'] ?? '').toString()),
      mode: (json['mode'] ?? 'desktop').toString(),
      transport: (json['transport'] ?? 'relay').toString(),
      timeMs: (json['timeMs'] is num) ? (json['timeMs'] as num).toInt() : 0,
    );
  }
}

class MobileClientConfig {
  final String regionMode; // auto | cn | global | custom
  final String cnServer;
  final String cnRelay;
  final String cnKey;
  final String globalServer;
  final String globalRelay;
  final String globalKey;
  final String customIdServer;
  final String customRelayServer;
  final String customServerKey;
  final bool alwaysRelay;
  final List<FavoriteEntry> favorites;
  final List<RecentEntry> recents;

  const MobileClientConfig({
    this.regionMode = 'auto',
    this.cnServer = defaultCnServer,
    this.cnRelay = defaultCnRelay,
    this.cnKey = defaultCnKey,
    this.globalServer = defaultGlobalServer,
    this.globalRelay = '',
    this.globalKey = defaultGlobalKey,
    this.customIdServer = '',
    this.customRelayServer = '',
    this.customServerKey = '',
    this.alwaysRelay = false,
    this.favorites = const [],
    this.recents = const [],
  });

  MobileClientConfig copyWith({
    String? regionMode,
    String? cnServer,
    String? cnRelay,
    String? cnKey,
    String? globalServer,
    String? globalRelay,
    String? globalKey,
    String? customIdServer,
    String? customRelayServer,
    String? customServerKey,
    bool? alwaysRelay,
    List<FavoriteEntry>? favorites,
    List<RecentEntry>? recents,
  }) {
    return MobileClientConfig(
      regionMode: regionMode ?? this.regionMode,
      cnServer: cnServer ?? this.cnServer,
      cnRelay: cnRelay ?? this.cnRelay,
      cnKey: cnKey ?? this.cnKey,
      globalServer: globalServer ?? this.globalServer,
      globalRelay: globalRelay ?? this.globalRelay,
      globalKey: globalKey ?? this.globalKey,
      customIdServer: customIdServer ?? this.customIdServer,
      customRelayServer: customRelayServer ?? this.customRelayServer,
      customServerKey: customServerKey ?? this.customServerKey,
      alwaysRelay: alwaysRelay ?? this.alwaysRelay,
      favorites: favorites ?? this.favorites,
      recents: recents ?? this.recents,
    );
  }

  Map<String, dynamic> toJson() => {
    'regionMode': normalizeRegionMode(regionMode),
    'cnServer': cnServer.trim(),
    'cnRelay': cnRelay.trim(),
    'cnKey': cnKey.trim(),
    'globalServer': globalServer.trim(),
    'globalRelay': globalRelay.trim(),
    'globalKey': globalKey.trim(),
    'customIdServer': customIdServer.trim(),
    'customRelayServer': customRelayServer.trim(),
    'customServerKey': customServerKey.trim(),
    'alwaysRelay': alwaysRelay,
    'favorites': favorites.map((f) => f.toJson()).toList(),
    'recents': recents.map((r) => r.toJson()).toList(),
  };

  factory MobileClientConfig.fromJson(Map<String, dynamic> json) {
    final favs = <FavoriteEntry>[];
    if (json['favorites'] is List) {
      for (final item in (json['favorites'] as List)) {
        if (item is Map<String, dynamic>) {
          final e = FavoriteEntry.fromJson(item);
          if (e.id.isNotEmpty) favs.add(e);
        }
      }
    }
    final recs = <RecentEntry>[];
    if (json['recents'] is List) {
      for (final item in (json['recents'] as List)) {
        if (item is Map<String, dynamic>) {
          final e = RecentEntry.fromJson(item);
          if (e.id.isNotEmpty) recs.add(e);
        }
      }
    }
    String pickOrDefault(dynamic val, String fallback) {
      final s = (val ?? '').toString().trim();
      return s.isEmpty ? fallback : s;
    }

    return MobileClientConfig(
      regionMode: normalizeRegionMode((json['regionMode'] ?? 'auto').toString()),
      cnServer: pickOrDefault(json['cnServer'], defaultCnServer),
      cnRelay: pickOrDefault(json['cnRelay'], defaultCnRelay),
      cnKey: pickOrDefault(json['cnKey'], defaultCnKey),
      globalServer: pickOrDefault(json['globalServer'], defaultGlobalServer),
      globalRelay: (json['globalRelay'] ?? '').toString().trim(),
      globalKey: (json['globalKey'] ?? defaultGlobalKey).toString().trim(),
      customIdServer: (json['customIdServer'] ?? '').toString().trim(),
      customRelayServer: (json['customRelayServer'] ?? '').toString().trim(),
      customServerKey: (json['customServerKey'] ?? '').toString().trim(),
      alwaysRelay: json['alwaysRelay'] == true,
      favorites: favs,
      recents: recs,
    );
  }
}

class MobileConfigStore {
  final String storageDir;
  MobileClientConfig _cfg = const MobileClientConfig();

  MobileConfigStore(this.storageDir);

  MobileClientConfig get config => _cfg;

  File get _file => File('$storageDir/config.json');

  Future<void> load() async {
    try {
      if (await _file.exists()) {
        final decoded = jsonDecode(await _file.readAsString());
        if (decoded is Map<String, dynamic>) {
          _cfg = MobileClientConfig.fromJson(decoded);
        }
      }
    } catch (_) {}
  }

  Future<void> _saveChain = Future<void>.value();

  Future<void> save(MobileClientConfig next) {
    _cfg = next;
    final snapshot = _cfg.toJson();
    final op = _saveChain.then((_) async {
      final dir = Directory(storageDir);
      if (!await dir.exists()) {
        await dir.create(recursive: true);
      }
      final tmp = File('$storageDir/config.json.tmp.${randomHex(4)}');
      await tmp.writeAsString(
        const JsonEncoder.withIndent('  ').convert(snapshot),
        flush: true,
      );
      await tmp.rename(_file.path);
    });
    _saveChain = op.catchError((_) {});
    return op;
  }

  Future<void> upsertFavorite(String rawId, String alias) async {
    final id = normalizeId(rawId);
    if (id.length < 6) return;
    final list = _cfg.favorites.where((f) => f.id != id).toList();
    list.insert(
      0,
      FavoriteEntry(id: id, alias: alias.trim().isEmpty ? formatId(id) : alias.trim()),
    );
    await save(_cfg.copyWith(favorites: list));
  }

  Future<void> removeFavorite(String rawId) async {
    final id = normalizeId(rawId);
    final list = _cfg.favorites.where((f) => f.id != id).toList();
    await save(_cfg.copyWith(favorites: list));
  }

  Future<void> recordRecent(String rawId, String mode, String transport) async {
    final id = normalizeId(rawId);
    if (id.isEmpty) return;
    final list = _cfg.recents.where((r) => r.id != id).toList();
    list.insert(
      0,
      RecentEntry(
        id: id,
        mode: mode,
        transport: transport,
        timeMs: DateTime.now().millisecondsSinceEpoch,
      ),
    );
    if (list.length > 15) {
      list.removeRange(15, list.length);
    }
    await save(_cfg.copyWith(recents: list));
  }
}

class ServerEndpoint {
  final String node; // cn | global | custom
  final String label;
  final String shortLabel;
  final String idServer;
  final String relayServer;
  final String serverKey;

  const ServerEndpoint({
    required this.node,
    required this.label,
    required this.shortLabel,
    required this.idServer,
    required this.relayServer,
    required this.serverKey,
  });

  bool get isConfigured => idServer.trim().isNotEmpty;
}

class GeoDecision {
  final String mode;
  final ServerEndpoint primary;
  final ServerEndpoint? secondary;
  final bool enableStandby;
  final String detectedRegion;
  final String observedIp;
  final String reason;

  const GeoDecision({
    required this.mode,
    required this.primary,
    this.secondary,
    this.enableStandby = false,
    required this.detectedRegion,
    this.observedIp = '',
    required this.reason,
  });
}

String normalizeRegionMode(String raw) {
  switch (raw.trim().toLowerCase()) {
    case 'cn':
    case 'mainland':
      return 'cn';
    case 'global':
    case 'overseas':
    case 'google':
      return 'global';
    case 'custom':
      return 'custom';
    default:
      return 'auto';
  }
}

class _GeoProbeResult {
  final String source;
  final bool reachable;
  final String observedIp;
  final String country;
  final bool isCn;
  final bool isPublic;

  const _GeoProbeResult({
    required this.source,
    this.reachable = false,
    this.observedIp = '',
    this.country = '',
    this.isCn = false,
    this.isPublic = false,
  });
}

bool _isPublicIpString(String ip) {
  final s = ip.trim();
  if (s.isEmpty) return false;
  final parsed = InternetAddress.tryParse(s);
  if (parsed == null) return false;
  if (parsed.isLoopback || parsed.isLinkLocal || parsed.isMulticast) {
    return false;
  }
  if (parsed.type == InternetAddressType.IPv4) {
    final b = parsed.rawAddress;
    if (b[0] == 10 ||
        b[0] == 127 ||
        b[0] == 0 ||
        (b[0] == 172 && b[1] >= 16 && b[1] <= 31) ||
        (b[0] == 192 && b[1] == 168) ||
        (b[0] == 100 && b[1] >= 64 && b[1] <= 127)) {
      return false;
    }
  } else if (parsed.type == InternetAddressType.IPv6) {
    final b = parsed.rawAddress;
    if ((b[0] & 0xfe) == 0xfc) return false;
  }
  return true;
}

Future<_GeoProbeResult> _probeCloudGeoHttp(
  String source,
  String endpoint,
  Duration timeout,
) async {
  HttpClient? client;
  try {
    final geoUrl = resolveHttpEndpoint(endpoint, '/geo');
    client = HttpClient()..connectionTimeout = timeout;
    final req = await client.getUrl(Uri.parse(geoUrl)).timeout(timeout);
    final resp = await req.close().timeout(timeout);
    if (resp.statusCode != 200) {
      return _GeoProbeResult(source: source);
    }
    final body = await resp.transform(utf8.decoder).join().timeout(timeout);
    final decoded = jsonDecode(body);
    if (decoded is! Map<String, dynamic> || decoded['ok'] != true) {
      return _GeoProbeResult(source: source);
    }
    final obsIp = (decoded['observedIp'] ?? '').toString().trim();
    final country = (decoded['country'] ?? '').toString().trim();
    final isCn = decoded['isMainlandChina'] == true || country.toUpperCase() == 'CN';
    return _GeoProbeResult(
      source: source,
      reachable: true,
      observedIp: obsIp,
      country: country,
      isCn: isCn,
      isPublic: _isPublicIpString(obsIp) || country.isNotEmpty,
    );
  } catch (_) {
    return _GeoProbeResult(source: source);
  } finally {
    client?.close(force: true);
  }
}

Future<_GeoProbeResult> _probeTcpServerGeo(
  String source,
  String idServer,
  Duration timeout,
) async {
  final hp = parseServerHostPort(idServer, 21116);
  if (hp == null || hp.host.isEmpty || hp.port <= 1) {
    return _GeoProbeResult(source: source);
  }
  final sw = Stopwatch()..start();
  final natTimeout = Duration(
    milliseconds: (timeout.inMilliseconds * 0.6).round().clamp(400, 1100),
  );
  ByteStreamConn? conn;
  try {
    conn = await ByteStreamConn.connectTcp(
      hp.host,
      hp.port - 1,
      timeout: natTimeout,
    );
    final remMs = (timeout.inMilliseconds - sw.elapsedMilliseconds).clamp(
      250,
      1200,
    );
    final nr = await conn.readJsonFrame(
      maxSignalingFrame,
      timeout: Duration(milliseconds: remMs),
    );
    final obsIp = (nr['observedIp'] ?? '').toString().trim();
    return _GeoProbeResult(
      source: source,
      reachable: true,
      observedIp: obsIp,
      isPublic: _isPublicIpString(obsIp),
    );
  } catch (_) {
    final remMs = timeout.inMilliseconds - sw.elapsedMilliseconds;
    if (remMs < 200) {
      return _GeoProbeResult(source: source);
    }
    try {
      final sock = await Socket.connect(
        hp.host,
        hp.port,
        timeout: Duration(milliseconds: remMs.clamp(200, 1000)),
      );
      sock.destroy();
      return _GeoProbeResult(source: source, reachable: true);
    } catch (_) {
      return _GeoProbeResult(source: source);
    }
  } finally {
    await conn?.close();
  }
}

bool _isMainlandTimezone() {
  final envTz = (Platform.environment['TZ'] ?? '').trim();
  if (const {
    'Asia/Shanghai',
    'Asia/Chongqing',
    'Asia/Harbin',
    'Asia/Urumqi',
    'PRC',
  }.contains(envTz)) {
    return true;
  }
  final now = DateTime.now();
  if (now.timeZoneOffset.inHours != 8) {
    return false;
  }
  final locale = Platform.localeName.toLowerCase();
  if (locale.contains('zh_cn') ||
      locale.contains('zh-cn') ||
      locale.contains('hans_cn')) {
    return true;
  }
  final tzName = now.timeZoneName.toUpperCase();
  if (tzName == 'CST' &&
      !locale.contains('zh_tw') &&
      !locale.contains('zh-tw') &&
      !locale.contains('zh_hk') &&
      !locale.contains('zh-hk')) {
    return true;
  }
  return false;
}

/// Smart dual-region routing: Mainland China -> VPS TCP server; Overseas -> Google Cloud WSS server
/// with cross-border standby on Mainland VPS.
Future<GeoDecision> resolveGeoRouting(MobileClientConfig cfg) async {
  final cnEp = ServerEndpoint(
    node: 'cn',
    label: '中国大陆节点 (VPS)',
    shortLabel: '大陆节点 (VPS)',
    idServer: cfg.cnServer.trim(),
    relayServer: cfg.cnRelay.trim(),
    serverKey: cfg.cnKey.trim(),
  );
  final globalEp = ServerEndpoint(
    node: 'global',
    label: '海外全球节点 (Google)',
    shortLabel: '海外节点 (Google)',
    idServer: cfg.globalServer.trim(),
    relayServer: cfg.globalRelay.trim(),
    serverKey: cfg.globalKey.trim(),
  );
  final customEp = ServerEndpoint(
    node: 'custom',
    label: '自定义服务器',
    shortLabel: '自定义节点',
    idServer: cfg.customIdServer.trim(),
    relayServer: cfg.customRelayServer.trim(),
    serverKey: cfg.customServerKey.trim(),
  );

  var mode = normalizeRegionMode(cfg.regionMode);
  if (mode == 'custom') {
    if (customEp.isConfigured || (!cnEp.isConfigured && !globalEp.isConfigured)) {
      return GeoDecision(
        mode: 'custom',
        primary: customEp,
        detectedRegion: 'CUSTOM',
        reason: '手动指定自定义服务器',
      );
    }
    mode = 'auto';
  }

  if (mode == 'cn') {
    return GeoDecision(
      mode: 'cn',
      primary: cnEp.isConfigured ? cnEp : customEp,
      secondary: globalEp.isConfigured ? globalEp : null,
      enableStandby: false,
      detectedRegion: 'CN',
      reason: '已固定使用中国大陆 VPS 服务端',
    );
  }

  if (mode == 'global') {
    return GeoDecision(
      mode: 'global',
      primary: globalEp.isConfigured ? globalEp : customEp,
      secondary: cnEp.isConfigured ? cnEp : null,
      enableStandby: cnEp.isConfigured,
      detectedRegion: 'GLOBAL',
      reason: '已固定使用 Google 海外服务端',
    );
  }

  // Smart auto mode
  if (!cnEp.isConfigured && !globalEp.isConfigured) {
    return GeoDecision(
      mode: 'auto',
      primary: customEp,
      detectedRegion: 'UNKNOWN',
      reason: '未配置双区节点，使用自定义服务器',
    );
  }
  if (!globalEp.isConfigured) {
    return GeoDecision(
      mode: 'auto',
      primary: cnEp,
      detectedRegion: 'CN',
      reason: '仅配置了中国大陆 VPS 节点',
    );
  }
  if (!cnEp.isConfigured) {
    return GeoDecision(
      mode: 'auto',
      primary: globalEp,
      detectedRegion: 'GLOBAL',
      reason: '仅配置了 Google 海外节点',
    );
  }

  const probeTimeout = Duration(milliseconds: 1800);
  final gFuture = isWebSocketEndpoint(globalEp.idServer)
      ? _probeCloudGeoHttp('global', globalEp.idServer, probeTimeout)
      : _probeTcpServerGeo('global', globalEp.idServer, probeTimeout);
  final cFuture = isWebSocketEndpoint(cnEp.idServer)
      ? _probeCloudGeoHttp('cn', cnEp.idServer, probeTimeout)
      : _probeTcpServerGeo('cn', cnEp.idServer, probeTimeout);

  final results = await Future.wait([gFuture, cFuture]);
  final gRes = results[0];
  final cRes = results[1];

  if (gRes.reachable && gRes.isCn) {
    return GeoDecision(
      mode: 'auto',
      primary: cnEp,
      secondary: globalEp,
      enableStandby: false,
      detectedRegion: 'CN',
      observedIp: gRes.observedIp,
      reason: '检测到中国大陆公网 IP (${gRes.observedIp})，已自动接入大陆 VPS 服务端',
    );
  }
  if (gRes.reachable && gRes.isPublic && !gRes.isCn) {
    return GeoDecision(
      mode: 'auto',
      primary: globalEp,
      secondary: cnEp,
      enableStandby: cRes.reachable,
      detectedRegion: gRes.country.isNotEmpty ? gRes.country : 'GLOBAL',
      observedIp: gRes.observedIp,
      reason: '检测到海外网络 (${gRes.observedIp})，已自动接入 Google 海外服务端',
    );
  }
  if (!gRes.reachable && cRes.reachable) {
    return GeoDecision(
      mode: 'auto',
      primary: cnEp,
      secondary: globalEp,
      enableStandby: false,
      detectedRegion: 'CN',
      observedIp: cRes.observedIp,
      reason: '海外 Google 节点不可达，已自动接入中国大陆 VPS 服务端',
    );
  }
  if (gRes.reachable && !cRes.reachable) {
    return GeoDecision(
      mode: 'auto',
      primary: globalEp,
      secondary: cnEp,
      enableStandby: false,
      detectedRegion: 'GLOBAL',
      observedIp: gRes.observedIp,
      reason: '已自动接入可达的 Google 海外服务端',
    );
  }

  if (_isMainlandTimezone()) {
    return GeoDecision(
      mode: 'auto',
      primary: cnEp,
      secondary: globalEp,
      enableStandby: false,
      detectedRegion: 'CN',
      observedIp: cRes.observedIp,
      reason: '按中国大陆时区/语言策略自动接入大陆 VPS 服务端',
    );
  }

  return GeoDecision(
    mode: 'auto',
    primary: globalEp,
    secondary: cnEp,
    enableStandby: cRes.reachable,
    detectedRegion: 'GLOBAL',
    observedIp: gRes.observedIp,
    reason: '已自动接入 Google 海外服务端',
  );
}
