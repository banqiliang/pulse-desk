import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:pulsedesk_mobile/core/geo_router.dart';
import 'package:pulsedesk_mobile/core/host_engine.dart';
import 'package:pulsedesk_mobile/core/native_bridge.dart';
import 'package:pulsedesk_mobile/main.dart';

void main() {
  testWidgets('PulseDesk mobile 4-tab UI renders device ID and tabs cleanly', (
    WidgetTester tester,
  ) async {
    late Directory tmpDir;
    late MobileHostEngine engine;

    await tester.runAsync(() async {
      tmpDir = await Directory.systemTemp.createTemp('pulsedesk-ui-test-');
      engine = MobileHostEngine(
        bridge: NativeBridge(overrideStorageDir: tmpDir.path),
      );
      await engine.initialize();
      await engine.updateConfig(
        const MobileClientConfig(
          regionMode: 'custom',
          customIdServer: '',
        ),
      );
    });

    await tester.pumpWidget(PulseDeskMobileApp(injectedEngine: engine));
    await tester.pump();

    expect(find.text('PulseDesk'), findsOneWidget);
    expect(find.text('远程控制'), findsWidgets);
    expect(find.text('本机被控'), findsOneWidget);
    expect(find.text('文件收发箱'), findsOneWidget);
    expect(find.text('节点分流'), findsOneWidget);

    await tester.tap(find.text('本机被控'));
    await tester.pump();
    expect(find.text('允许电脑或其他手机远程控制本机'), findsOneWidget);
    expect(find.text(engine.tempPass), findsOneWidget);

    await tester.tap(find.text('文件收发箱'));
    await tester.pump();
    expect(find.text('本机 E2EE 安全文件收发箱'), findsOneWidget);

    await tester.tap(find.text('节点分流'));
    await tester.pump();
    expect(find.textContaining('区域路由策略'), findsOneWidget);

    // Unmount widget tree so periodic timers dispose cleanly before FakeAsync verification
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pump();

    await tester.runAsync(() async {
      await engine.stop();
      try {
        await tmpDir.delete(recursive: true);
      } catch (_) {}
    });
  });
}
