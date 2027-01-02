import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:pulsedesk_mobile/core/controller_session.dart';
import 'package:pulsedesk_mobile/core/geo_router.dart';
import 'package:pulsedesk_mobile/core/host_engine.dart';
import 'package:pulsedesk_mobile/core/native_bridge.dart';
import 'package:pulsedesk_mobile/core/wire_stream.dart';

Future<RegExpMatch> _waitForProcessLine(
  Process proc,
  RegExp pattern, {
  Duration timeout = const Duration(seconds: 15),
}) {
  final completer = Completer<RegExpMatch>();
  final buf = StringBuffer();

  void check(String chunk) {
    buf.write(chunk);
    if (!completer.isCompleted) {
      final m = pattern.firstMatch(buf.toString());
      if (m != null) {
        completer.complete(m);
      }
    }
  }

  proc.stdout.transform(utf8.decoder).listen(check);
  proc.stderr.transform(utf8.decoder).listen(check);
  proc.exitCode.then((code) {
    if (!completer.isCompleted) {
      completer.completeError(
        StateError('Process exited early ($code):\n$buf'),
      );
    }
  });

  return completer.future.timeout(
    timeout,
    onTimeout: () => throw TimeoutException('Timeout waiting for $pattern:\n$buf'),
  );
}

Future<void> _waitUntil(
  FutureOr<bool> Function() cond, {
  Duration timeout = const Duration(seconds: 12),
}) async {
  final end = DateTime.now().add(timeout);
  while (DateTime.now().isBefore(end)) {
    if (await cond()) return;
    await Future<void>.delayed(const Duration(milliseconds: 120));
  }
  throw TimeoutException('Condition not met within $timeout');
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  HttpOverrides.global = null;

  test(
    'Bidirectional E2EE Interop: Dart Mobile <-> Go Desktop across Mainland TCP & Overseas Cloud WS',
    () async {
      final repoRoot = Directory.current.parent.path;
      final tmp = await Directory.systemTemp.createTemp('pulsedesk-dart-go-e2ee-');
      final binDir = Directory('${tmp.path}/bin')..createSync(recursive: true);
      final cnData = Directory('${tmp.path}/cn-data')..createSync(recursive: true);
      final cloudData = Directory('${tmp.path}/cloud-data')
        ..createSync(recursive: true);
      final goHostRoot = Directory('${tmp.path}/go-host-root')
        ..createSync(recursive: true);
      final mobileDirA = Directory('${tmp.path}/mobile-a')
        ..createSync(recursive: true);
      final mobileDirB = Directory('${tmp.path}/mobile-b')
        ..createSync(recursive: true);

      File('${goHostRoot.path}/pc-hello.txt').writeAsStringSync(
        'HELLO_FROM_GO_PC_HOST\n',
      );

      final procs = <Process>[];
      MobileHostEngine? mobileCtrlHost;
      MobileHostEngine? mobileTargetHost;
      MobileControllerSession? dartSession;
      WebSocket? goLocalWs;

      try {
        // 1. Build real Go server & desktop client binaries
        for (final entry in const [
          ('./cmd/hbbs', 'hbbs'),
          ('./cmd/hbbr', 'hbbr'),
          ('./cmd/cloudserver', 'cloud'),
          ('./cmd/pulsedesk-utils', 'utils'),
          ('./cmd/pulsedesk', 'pulsedesk'),
        ]) {
          final res = await Process.run(
            'go',
            ['build', '-o', '${binDir.path}/${entry.$2}', entry.$1],
            workingDirectory: repoRoot,
          );
          expect(res.exitCode, 0, reason: 'go build ${entry.$1} failed: ${res.stderr}');
        }

        // Generate Ed25519 keypair for Mainland hbbs/hbbr
        final genRes = await Process.run(
          '${binDir.path}/utils',
          ['genkey', '-data', cnData.path],
        );
        expect(genRes.exitCode, 0);
        final cnPubKey = File('${cnData.path}/id_ed25519.pub')
            .readAsStringSync()
            .trim();
        expect(cnPubKey, isNotEmpty);

        // 2. Start Mainland TCP hbbs (34116) & hbbr (34117) + Overseas Cloud WS (38180)
        final hbbs = await Process.start('${binDir.path}/hbbs', [
          '-p',
          '34116',
          '-k',
          '_',
          '-data',
          cnData.path,
          '-admin',
          '',
        ]);
        procs.add(hbbs);
        await _waitForProcessLine(hbbs, RegExp(r'\[hbbs\] started'));

        final hbbr = await Process.start('${binDir.path}/hbbr', [
          '-p',
          '34117',
          '-k',
          '_',
          '-data',
          cnData.path,
        ]);
        procs.add(hbbr);
        await _waitForProcessLine(hbbr, RegExp(r'\[hbbr\] blind relay started'));

        final cloud = await Process.start('${binDir.path}/cloud', [
          '-b',
          '127.0.0.1',
          '-p',
          '38180',
          '-data',
          cloudData.path,
        ]);
        procs.add(cloud);
        await _waitForProcessLine(
          cloud,
          RegExp(r'\[pulsedesk-cloud\] listening on'),
        );

        // Start Xvfb :97 so Go PC Host has a real X11 display to capture
        final xvfb = await Process.start('Xvfb', [
          ':97',
          '-screen',
          '0',
          '1024x768x24',
          '-nolisten',
          'tcp',
        ]);
        procs.add(xvfb);
        await Future<void>.delayed(const Duration(milliseconds: 700));

        // 3. Start Go PC Host on Mainland TCP hbbs/hbbr
        final goPc = await Process.start(
          '${binDir.path}/pulsedesk',
          [
            '--region',
            'global',
            '--global-server',
            'http://127.0.0.1:38180',
            '--cn-server',
            '127.0.0.1:34116',
            '--cn-relay',
            '127.0.0.1:34117',
            '--cn-key',
            cnPubKey,
            '--password',
            'PCFIX99',
            '--root',
            goHostRoot.path,
            '--direct-port',
            '0',
            '--always-relay',
            '--allow-terminal',
            '--ephemeral',
            '--no-browser',
          ],
          environment: {...Platform.environment, 'DISPLAY': ':97'},
        );
        procs.add(goPc);
        final guiMatch = await _waitForProcessLine(
          goPc,
          RegExp(r'本地控制台:\s*http://(127\.0\.0\.1:\d+)/#token=([a-f0-9]+)'),
        );
        final guiAddr = guiMatch.group(1)!;
        final guiToken = guiMatch.group(2)!;

        // Query Go PC status until serverConnected == true
        late String goPcId;
        final httpClient = HttpClient();
        await _waitUntil(() async {
          final req = await httpClient.getUrl(
            Uri.parse('http://$guiAddr/local/status'),
          );
          req.headers.set('X-Local-Token', guiToken);
          final resp = await req.close();
          final body = jsonDecode(await resp.transform(utf8.decoder).join())
              as Map<String, dynamic>;
          if (body['serverConnected'] == true &&
              body['standbyConnected'] == true) {
            goPcId = (body['deviceId'] ?? '').toString();
            return goPcId.length == 9;
          }
          return false;
        });

        // =====================================================================
        // DIRECTION A: Dart Mobile Controller (on Mainland TCP) -> Go PC Host!
        // =====================================================================
        mobileCtrlHost = MobileHostEngine(
          bridge: NativeBridge(overrideStorageDir: mobileDirA.path),
        );
        await mobileCtrlHost.initialize();
        await mobileCtrlHost.updateConfig(
          MobileClientConfig(
            regionMode: 'cn',
            cnServer: '127.0.0.1:34116',
            cnRelay: '127.0.0.1:34117',
            cnKey: cnPubKey,
            globalServer: 'http://127.0.0.1:38180',
            alwaysRelay: true,
          ),
        );
        await _waitUntil(() => mobileCtrlHost!.serverConnected);

        dartSession = await MobileControllerSession.connect(
          hostEngine: mobileCtrlHost,
          targetId: goPcId,
          password: 'PCFIX99',
          mode: 'desktop',
          forceRelay: true,
        );

        // Verify live E2EE screen frames arrive from Go PC Host
        await _waitUntil(
          () =>
              dartSession!.latestImageBytes != null &&
              dartSession.latestImageBytes!.length > 100 &&
              dartSession.remoteWidth == 1024 &&
              dartSession.remoteHeight == 768,
        );

        // Verify E2EE File Manager (list + download + upload with SHA-256)
        final listed = await dartSession.listFiles('/');
        expect(listed.entries.any((e) => e.name == 'pc-hello.txt'), isTrue);

        final dl = await dartSession.downloadFileBytes('/pc-hello.txt');
        expect(utf8.decode(dl.bytes), 'HELLO_FROM_GO_PC_HOST\n');

        await dartSession.uploadFileBytes(
          remoteDir: '/',
          fileName: 'from-flutter-mobile.txt',
          bytes: Uint8List.fromList(utf8.encode('MOBILE_UPLOAD_SHA256_OK\n')),
        );
        expect(
          File('${goHostRoot.path}/from-flutter-mobile.txt').readAsStringSync(),
          'MOBILE_UPLOAD_SHA256_OK\n',
        );

        // Verify E2EE Remote Terminal
        await dartSession.openTerminal();
        await dartSession.sendTerminalInput('echo DART_CTRL_TO_GO_HOST_OK\n');
        await _waitUntil(
          () => dartSession!.terminalOutput.contains('DART_CTRL_TO_GO_HOST_OK'),
        );

        await dartSession.close();
        dartSession = null;

        // =====================================================================
        // DIRECTION B: Go PC Controller -> Dart MobileHostEngine (via Cloud WS)
        // =====================================================================
        final targetBridge = NativeBridge(overrideStorageDir: mobileDirB.path);
        mobileTargetHost = MobileHostEngine(bridge: targetBridge);
        await mobileTargetHost.initialize();
        mobileTargetHost.setFixedPass('MOB888');
        await mobileTargetHost.startMobileScreenShare();
        await mobileTargetHost.updateConfig(
          MobileClientConfig(
            regionMode: 'global',
            globalServer: 'http://127.0.0.1:38180',
            cnServer: '127.0.0.1:34116',
            cnRelay: '127.0.0.1:34117',
            cnKey: cnPubKey,
            alwaysRelay: true,
          ),
        );
        await _waitUntil(() => mobileTargetHost!.serverConnected);

        // Trigger Go PC Controller -> Dart MobileHostEngine via /local/connect
        final connReq = await httpClient.postUrl(
          Uri.parse('http://$guiAddr/local/connect'),
        );
        connReq.headers.set('X-Local-Token', guiToken);
        connReq.headers.contentType = ContentType.json;
        connReq.write(
          jsonEncode({
            'targetId': mobileTargetHost.identity.id,
            'password': 'MOB888',
            'mode': 'desktop',
            'forceRelay': true,
          }),
        );
        final connResp = await connReq.close();
        final connBody =
            jsonDecode(await connResp.transform(utf8.decoder).join())
                as Map<String, dynamic>;
        expect(connBody['ok'], isTrue, reason: 'Go->Dart connect failed: $connBody');
        final goSessionId = connBody['sessionId'].toString();

        // Open Go Controller local WS session to verify incoming mobile frames & send Android gestures
        var gotMobileBinaryFrame = false;
        final fsListCompleter = Completer<Map<String, dynamic>>();
        goLocalWs = await WebSocket.connect(
          'ws://$guiAddr/local/ws/session?token=$guiToken&sid=$goSessionId',
        );
        goLocalWs.listen((dynamic ev) {
          if (ev is List<int>) {
            final unpacked = unpackScreenFrame(Uint8List.fromList(ev));
            if (unpacked.width == 720 &&
                unpacked.height == 1600 &&
                unpacked.imageBytes.isNotEmpty) {
              gotMobileBinaryFrame = true;
            }
          } else if (ev is String) {
            final msg = jsonDecode(ev);
            if (msg is Map<String, dynamic> && msg['type'] == 'fs.list.res') {
              if (!fsListCompleter.isCompleted) fsListCompleter.complete(msg);
            }
          }
        });

        await _waitUntil(() => gotMobileBinaryFrame);

        // Send mouse tap, Android Back shortcut, and clipboard sync from Go PC -> Dart Mobile Host!
        goLocalWs.add(
          jsonEncode({
            'type': 'input.mouse',
            'payload': {'op': 'click', 'nx': 0.42, 'ny': 0.68, 'button': 'left'},
          }),
        );
        goLocalWs.add(
          jsonEncode({
            'type': 'input.shortcut',
            'payload': {'action': 'android_back'},
          }),
        );
        goLocalWs.add(
          jsonEncode({
            'type': 'clipboard.set',
            'reqId': 'c1',
            'payload': {'text': 'CLIP_FROM_PC_TO_PHONE'},
          }),
        );
        goLocalWs.add(
          jsonEncode({
            'type': 'fs.list',
            'reqId': 'f1',
            'payload': {'path': '/'},
          }),
        );

        final fsRes = await fsListCompleter.future.timeout(
          const Duration(seconds: 8),
        );
        final entries = (fsRes['payload'] as Map)['entries'] as List;
        expect(entries, isNotEmpty);

        await _waitUntil(
          () =>
              targetBridge.recordedEvents.any(
                (e) => e['kind'] == 'touch' && e['op'] == 'click',
              ) &&
              targetBridge.recordedEvents.any(
                (e) => e['kind'] == 'shortcut' && e['action'] == 'android_back',
              ) &&
              targetBridge.recordedEvents.any(
                (e) =>
                    e['kind'] == 'clipboard' &&
                    e['text'] == 'CLIP_FROM_PC_TO_PHONE',
              ),
        );

        httpClient.close(force: true);
      } finally {
        try {
          await goLocalWs?.close();
        } catch (_) {}
        try {
          await dartSession?.close();
        } catch (_) {}
        try {
          await mobileCtrlHost?.stop();
        } catch (_) {}
        try {
          await mobileTargetHost?.stop();
        } catch (_) {}
        for (final p in procs.reversed) {
          p.kill(ProcessSignal.sigterm);
        }
        await Future<void>.delayed(const Duration(milliseconds: 250));
        for (final p in procs) {
          p.kill(ProcessSignal.sigkill);
        }
        try {
          await tmp.delete(recursive: true);
        } catch (_) {}
      }
    },
    timeout: const Timeout(Duration(minutes: 2)),
  );
}
