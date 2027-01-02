import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:cryptography/cryptography.dart';

import 'wire_stream.dart';

final Ed25519 _ed25519 = Ed25519();
final X25519 _x25519 = X25519();
final AesGcm _aesGcm = AesGcm.with256bits();
final Sha256 _sha256 = Sha256();
final Hmac _hmacSha256 = Hmac.sha256();

class DeviceIdentity {
  final String id;
  final String uuid;
  final Uint8List seed32;
  final Uint8List pubKey32;
  final SimpleKeyPair keyPair;

  const DeviceIdentity({
    required this.id,
    required this.uuid,
    required this.seed32,
    required this.pubKey32,
    required this.keyPair,
  });

  String get pubB64 => base64Encode(pubKey32);

  static Future<DeviceIdentity> generate() async {
    final seed = randomBytes(32);
    final kp = await _ed25519.newKeyPairFromSeed(seed);
    final pub = await kp.extractPublicKey();
    return DeviceIdentity(
      id: generateDeviceId9(),
      uuid: randomHex(16),
      seed32: seed,
      pubKey32: Uint8List.fromList(pub.bytes),
      keyPair: kp,
    );
  }

  static Future<DeviceIdentity> loadOrCreate(String storageDir) async {
    final dir = Directory(storageDir);
    if (!await dir.exists()) {
      await dir.create(recursive: true);
    }
    final file = File('${dir.path}/identity.json');
    if (await file.exists()) {
      try {
        final raw = jsonDecode(await file.readAsString());
        if (raw is Map<String, dynamic>) {
          final id = normalizeId((raw['id'] ?? '').toString());
          final uuid = (raw['uuid'] ?? '').toString().trim();
          final seedB64 = (raw['seedB64'] ?? '').toString().trim();
          if (id.length == 9 && uuid.isNotEmpty && seedB64.isNotEmpty) {
            final seed = base64Decode(seedB64);
            if (seed.length == 32) {
              final kp = await _ed25519.newKeyPairFromSeed(seed);
              final pub = await kp.extractPublicKey();
              return DeviceIdentity(
                id: id,
                uuid: uuid,
                seed32: Uint8List.fromList(seed),
                pubKey32: Uint8List.fromList(pub.bytes),
                keyPair: kp,
              );
            }
          }
        }
      } catch (_) {}
    }

    final created = await generate();
    final tmpFile = File('${dir.path}/identity.json.tmp.${randomHex(4)}');
    await tmpFile.writeAsString(
      const JsonEncoder.withIndent('  ').convert({
        'id': created.id,
        'uuid': created.uuid,
        'seedB64': base64Encode(created.seed32),
        'pubB64': created.pubB64,
      }),
      flush: true,
    );
    await tmpFile.rename(file.path);
    return created;
  }
}

Uint8List? decodeBase64Nullable(dynamic value) {
  if (value == null) return null;
  final s = value.toString().trim();
  if (s.isEmpty) return null;
  try {
    return Uint8List.fromList(base64Decode(s));
  } catch (_) {
    return null;
  }
}

Uint8List? parseServerEdPub(String keyB64) {
  final b = decodeBase64Nullable(keyB64);
  if (b == null || b.length != 32) return null;
  return b;
}

Future<bool> verifyPeerCert({
  required Uint8List serverPub32,
  required String peerId,
  required Uint8List peerPub32,
  required Uint8List? sig64,
}) async {
  if (serverPub32.length != 32 ||
      peerPub32.length != 32 ||
      sig64 == null ||
      sig64.length != 64) {
    return false;
  }
  final msg = utf8.encode(
    'pulsedesk-idpk-v1|$peerId|${base64Encode(peerPub32)}',
  );
  final sig = Signature(
    sig64,
    publicKey: SimplePublicKey(serverPub32, type: KeyPairType.ed25519),
  );
  return _ed25519.verify(msg, signature: sig);
}

Future<Uint8List> computeTranscript({
  required String hostId,
  required Uint8List hostEph,
  required Uint8List ctrlEph,
  required Uint8List hostNonce,
  required Uint8List ctrlNonce,
}) async {
  final builder = BytesBuilder(copy: false)
    ..add(utf8.encode('pulsedesk-hs-v1|'))
    ..add(utf8.encode(hostId))
    ..addByte(0x7c) // '|'
    ..add(hostEph)
    ..addByte(0x7c)
    ..add(ctrlEph)
    ..addByte(0x7c)
    ..add(hostNonce)
    ..addByte(0x7c)
    ..add(ctrlNonce);
  final hash = await _sha256.hash(builder.toBytes());
  return Uint8List.fromList(hash.bytes);
}

Future<SecretKey> _deriveSessionKey({
  required SecretKey sharedSecret,
  required Uint8List salt64,
  required String info,
}) async {
  final hkdf = Hkdf(hmac: _hmacSha256, outputLength: 32);
  return hkdf.deriveKey(
    secretKey: sharedSecret,
    nonce: salt64,
    info: utf8.encode(info),
  );
}

Future<Uint8List> derivePassKey(String password, Uint8List salt) async {
  final norm = password.trim().toUpperCase();
  final pbkdf2 = Pbkdf2.hmacSha256(iterations: 60000, bits: 256);
  final sk = await pbkdf2.deriveKeyFromPassword(password: norm, nonce: salt);
  return Uint8List.fromList(await sk.extractBytes());
}

Future<Uint8List> computeAuthProof(
  Uint8List passKey32,
  Uint8List transcript32,
) async {
  final mac = await _hmacSha256.calculateMac(
    transcript32,
    secretKey: SecretKey(passKey32),
  );
  return Uint8List.fromList(mac.bytes);
}

Future<bool> verifyAuthProof({
  required Uint8List passKey32,
  required Uint8List transcript32,
  required Uint8List candidateProof,
}) async {
  final expected = await computeAuthProof(passKey32, transcript32);
  if (candidateProof.length != expected.length) return false;
  var diff = 0;
  for (var i = 0; i < expected.length; i++) {
    diff |= expected[i] ^ candidateProof[i];
  }
  return diff == 0;
}

Future<String> sha256Hex(List<int> bytes) async {
  final digest = await _sha256.hash(bytes);
  return bytesToHex(digest.bytes);
}

Future<String> sha256HexStream(Stream<List<int>> byteStream) async {
  final sink = _sha256.newHashSink();
  await for (final chunk in byteStream) {
    sink.add(chunk);
  }
  sink.close();
  final digest = await sink.hash();
  return bytesToHex(digest.bytes);
}

/// Bidirectional AES-256-GCM encrypted connection matching Go `protocol.EncryptedConn`.
class EncryptedSessionConn {
  final ByteStreamConn raw;
  final SecretKey sendKey;
  final SecretKey recvKey;

  int _sendSeq = 0;
  int _recvSeq = 0;
  Future<void> _sendChain = Future<void>.value();
  Future<void> _recvChain = Future<void>.value();

  EncryptedSessionConn({
    required this.raw,
    required this.sendKey,
    required this.recvKey,
  });

  String get remoteLabel => raw.remoteLabel;

  static (Uint8List nonce12, Uint8List aad8) _buildNonceAndAad(int seq) {
    final nonce = Uint8List(12);
    final aad = Uint8List(8);
    final nBd = ByteData.sublistView(nonce);
    final aBd = ByteData.sublistView(aad);
    final hi = (seq ~/ 0x100000000) & 0xFFFFFFFF;
    final lo = seq & 0xFFFFFFFF;
    nBd.setUint32(4, hi, Endian.big);
    nBd.setUint32(8, lo, Endian.big);
    aBd.setUint32(0, hi, Endian.big);
    aBd.setUint32(4, lo, Endian.big);
    return (nonce, aad);
  }

  Future<void> writeFrame(
    int msgType,
    Uint8List payload, {
    Duration timeout = const Duration(seconds: 20),
  }) {
    if (payload.length > maxSessionFrame) {
      return Future<void>.error(
        ArgumentError('加密帧负载超过上限: ${payload.length}'),
      );
    }
    final completer = Completer<void>();
    _sendChain = _sendChain.then((_) async {
      try {
        final seq = _sendSeq++;
        final (nonce, aad) = _buildNonceAndAad(seq);
        final plain = Uint8List(1 + payload.length);
        plain[0] = msgType;
        if (payload.isNotEmpty) {
          plain.setRange(1, plain.length, payload);
        }
        final box = await _aesGcm.encrypt(
          plain,
          secretKey: sendKey,
          nonce: nonce,
          aad: aad,
        );
        final ctLen = box.cipherText.length + box.mac.bytes.length;
        final wire = Uint8List(4 + ctLen);
        ByteData.sublistView(wire).setUint32(0, ctLen, Endian.big);
        wire.setRange(4, 4 + box.cipherText.length, box.cipherText);
        wire.setRange(4 + box.cipherText.length, wire.length, box.mac.bytes);
        await raw.writeRaw(wire, timeout: timeout);
        completer.complete();
      } catch (e, st) {
        completer.completeError(e, st);
      }
    });
    return completer.future;
  }

  Future<void> writeJson(
    Map<String, dynamic> envelope, {
    Duration timeout = const Duration(seconds: 20),
  }) {
    final bytes = Uint8List.fromList(utf8.encode(jsonEncode(envelope)));
    return writeFrame(msgJson, bytes, timeout: timeout);
  }

  Future<WireFrame> readFrame(
    int maxSize, {
    Duration? timeout,
  }) {
    final completer = Completer<WireFrame>();
    _recvChain = _recvChain.then((_) async {
      try {
        final hdr = await raw.readExact(4, timeout: timeout);
        final ctLen = ByteData.sublistView(hdr).getUint32(0, Endian.big);
        const overhead = 16;
        if (ctLen < 1 + overhead || ctLen > maxSize + 1 + overhead) {
          unawaited(raw.close());
          throw FormatException('加密帧长度异常: $ctLen');
        }
        final ct = await raw.readExact(
          ctLen,
          timeout: timeout ?? const Duration(seconds: 45),
        );
        final seq = _recvSeq++;
        final (nonce, aad) = _buildNonceAndAad(seq);
        final cipherPart = Uint8List.sublistView(ct, 0, ctLen - overhead);
        final macPart = Uint8List.sublistView(ct, ctLen - overhead, ctLen);
        final box = SecretBox(
          cipherPart,
          nonce: nonce,
          mac: Mac(macPart),
        );
        final plain = await _aesGcm.decrypt(
          box,
          secretKey: recvKey,
          aad: aad,
        );
        if (plain.isEmpty) {
          unawaited(raw.close());
          throw const FormatException('解密后的帧为空');
        }
        final payloadView = plain is Uint8List
            ? Uint8List.sublistView(plain, 1)
            : Uint8List.fromList(plain.sublist(1));
        completer.complete(WireFrame(plain[0], payloadView));
      } catch (e, st) {
        unawaited(raw.close());
        completer.completeError(e, st);
      }
    });
    return completer.future;
  }

  Future<void> close() => raw.close();
}

class ControllerHandshakeResult {
  final EncryptedSessionConn conn;
  final Uint8List transcript;
  final Uint8List passSalt;

  const ControllerHandshakeResult({
    required this.conn,
    required this.transcript,
    required this.passSalt,
  });
}

class HostHandshakeResult {
  final EncryptedSessionConn conn;
  final Uint8List transcript;

  const HostHandshakeResult({
    required this.conn,
    required this.transcript,
  });
}

Future<ControllerHandshakeResult> handshakeAsController({
  required ByteStreamConn raw,
  required String targetId,
  required Uint8List? serverPub32,
}) async {
  const hsTimeout = Duration(seconds: 12);
  const maxHsPayload = 16 * 1024;

  final hh = await raw.readJsonFrame(maxHsPayload, timeout: hsTimeout);
  final hostId = (hh['hostId'] ?? '').toString();
  if (hostId != targetId) {
    throw StateError('被控端 ID 不匹配 ($hostId != $targetId)，拒绝连接');
  }
  final hostEdPub = decodeBase64Nullable(hh['hostEdPub']);
  final hostEph = decodeBase64Nullable(hh['ephPub']);
  final hostNonce = decodeBase64Nullable(hh['nonce']);
  final passSalt = decodeBase64Nullable(hh['passSalt']);
  final serverSig = decodeBase64Nullable(hh['serverSig']);

  if (hostEdPub == null ||
      hostEdPub.length != 32 ||
      hostEph == null ||
      hostEph.length != 32 ||
      hostNonce == null ||
      hostNonce.length != 32 ||
      passSalt == null ||
      passSalt.length < 8) {
    throw StateError('被控端握手参数无效');
  }

  if (serverPub32 != null && serverPub32.length == 32) {
    var valid = await verifyPeerCert(
      serverPub32: serverPub32,
      peerId: targetId,
      peerPub32: hostEdPub,
      sig64: serverSig,
    );
    if (!valid && hh['altServerSigs'] is List) {
      for (final item in (hh['altServerSigs'] as List)) {
        final altSig = decodeBase64Nullable(item);
        if (await verifyPeerCert(
          serverPub32: serverPub32,
          peerId: targetId,
          peerPub32: hostEdPub,
          sig64: altSig,
        )) {
          valid = true;
          break;
        }
      }
    }
    if (!valid) {
      throw StateError('服务器签名校验失败：可能存在中间人攻击或服务器公钥不匹配');
    }
  }

  final ctrlEphKp = await _x25519.newKeyPair();
  final ctrlEphPub = Uint8List.fromList(
    (await ctrlEphKp.extractPublicKey()).bytes,
  );
  final ctrlNonce = randomBytes(32);

  await raw.writeJsonFrame(
    {
      'ephPub': base64Encode(ctrlEphPub),
      'nonce': base64Encode(ctrlNonce),
    },
    timeout: hsTimeout,
  );

  final transcript = await computeTranscript(
    hostId: targetId,
    hostEph: hostEph,
    ctrlEph: ctrlEphPub,
    hostNonce: hostNonce,
    ctrlNonce: ctrlNonce,
  );

  final pf = await raw.readJsonFrame(maxHsPayload, timeout: hsTimeout);
  final sigBytes = decodeBase64Nullable(pf['sig']);
  if (sigBytes == null || sigBytes.length != 64) {
    throw StateError('无效的被控端身份证明');
  }
  final sigOk = await _ed25519.verify(
    transcript,
    signature: Signature(
      sigBytes,
      publicKey: SimplePublicKey(hostEdPub, type: KeyPairType.ed25519),
    ),
  );
  if (!sigOk) {
    throw StateError('被控端身份签名校验失败');
  }

  final shared = await _x25519.sharedSecretKey(
    keyPair: ctrlEphKp,
    remotePublicKey: SimplePublicKey(hostEph, type: KeyPairType.x25519),
  );
  final salt = Uint8List(64)
    ..setRange(0, 32, hostNonce)
    ..setRange(32, 64, ctrlNonce);
  final recvKey = await _deriveSessionKey(
    sharedSecret: shared,
    salt64: salt,
    info: 'pulsedesk-h2c',
  );
  final sendKey = await _deriveSessionKey(
    sharedSecret: shared,
    salt64: salt,
    info: 'pulsedesk-c2h',
  );

  return ControllerHandshakeResult(
    conn: EncryptedSessionConn(raw: raw, sendKey: sendKey, recvKey: recvKey),
    transcript: transcript,
    passSalt: passSalt,
  );
}

Future<HostHandshakeResult> handshakeAsHost({
  required ByteStreamConn raw,
  required DeviceIdentity identity,
  required Uint8List? primaryCert,
  required List<Uint8List> altCerts,
  required Uint8List passSalt,
}) async {
  const hsTimeout = Duration(seconds: 12);
  const maxHsPayload = 16 * 1024;

  final hostEphKp = await _x25519.newKeyPair();
  final hostEphPub = Uint8List.fromList(
    (await hostEphKp.extractPublicKey()).bytes,
  );
  final hostNonce = randomBytes(32);

  final helloPayload = <String, dynamic>{
    'hostId': identity.id,
    'hostEdPub': base64Encode(identity.pubKey32),
    'serverSig': primaryCert != null ? base64Encode(primaryCert) : null,
    if (altCerts.isNotEmpty)
      'altServerSigs': altCerts.map((c) => base64Encode(c)).toList(),
    'ephPub': base64Encode(hostEphPub),
    'nonce': base64Encode(hostNonce),
    'passSalt': base64Encode(passSalt),
  };

  await raw.writeJsonFrame(helloPayload, timeout: hsTimeout);

  final hc = await raw.readJsonFrame(maxHsPayload, timeout: hsTimeout);
  final ctrlEph = decodeBase64Nullable(hc['ephPub']);
  final ctrlNonce = decodeBase64Nullable(hc['nonce']);
  if (ctrlEph == null ||
      ctrlEph.length != 32 ||
      ctrlNonce == null ||
      ctrlNonce.length != 32) {
    throw StateError('主控端握手参数无效');
  }

  final transcript = await computeTranscript(
    hostId: identity.id,
    hostEph: hostEphPub,
    ctrlEph: ctrlEph,
    hostNonce: hostNonce,
    ctrlNonce: ctrlNonce,
  );

  final proofSig = await _ed25519.sign(transcript, keyPair: identity.keyPair);
  await raw.writeJsonFrame(
    {'sig': base64Encode(proofSig.bytes)},
    timeout: hsTimeout,
  );

  final shared = await _x25519.sharedSecretKey(
    keyPair: hostEphKp,
    remotePublicKey: SimplePublicKey(ctrlEph, type: KeyPairType.x25519),
  );
  final salt = Uint8List(64)
    ..setRange(0, 32, hostNonce)
    ..setRange(32, 64, ctrlNonce);
  final sendKey = await _deriveSessionKey(
    sharedSecret: shared,
    salt64: salt,
    info: 'pulsedesk-h2c',
  );
  final recvKey = await _deriveSessionKey(
    sharedSecret: shared,
    salt64: salt,
    info: 'pulsedesk-c2h',
  );

  return HostHandshakeResult(
    conn: EncryptedSessionConn(raw: raw, sendKey: sendKey, recvKey: recvKey),
    transcript: transcript,
  );
}
