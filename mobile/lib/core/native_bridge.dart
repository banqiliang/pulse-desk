import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/services.dart';

class NativePlatformStatus {
  final String os;
  final String hostname;
  final String storageDir;
  final bool screenCaptureActive;
  final bool accessibilityActive;
  final int screenWidth;
  final int screenHeight;

  const NativePlatformStatus({
    required this.os,
    required this.hostname,
    required this.storageDir,
    required this.screenCaptureActive,
    required this.accessibilityActive,
    required this.screenWidth,
    required this.screenHeight,
  });
}

class CapturedMobileFrame {
  final Uint8List jpegBytes;
  final int width;
  final int height;

  const CapturedMobileFrame({
    required this.jpegBytes,
    required this.width,
    required this.height,
  });
}

/// Valid 16x16 dark-teal 4:2:0 baseline JPEG used in headless automated Dart-Go tests.
final Uint8List _fallbackTestJpeg = base64Decode(
  '/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEB'
  'AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQH/2wBDAQEBAQEBAQEBAQEBAQEB'
  'AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQH/wAAR'
  'CAAQABADASIAAhEBAxEB/8QAHwAAAQUBAQEBAQEAAAAAAAAAAAECAwQFBgcICQoL/8QAtRAA'
  'AgEDAwIEAwUFBAQAAAF9AQIDAAQRBRIhMUEGE1FhByJxFDKBkaEII0KxwRVS0fAkM2JyggkK'
  'FhcYGRolJicoKSo0NTY3ODk6Q0RFRkdISUpTVFVWV1hZWmNkZWZnaGlqc3R1dnd4eXqDhIWG'
  'h4iJipKTlJWWl5iZmqKjpKWmp6ipqrKztLW2t7i5usLDxMXGx8jJytLT1NXW19jZ2uHi4+Tl'
  '5ufo6erx8vP09fb3+Pn6/8QAHwEAAwEBAQEBAQEBAQAAAAAAAAECAwQFBgcICQoL/8QAtREA'
  'AgECBAQDBAcFBAQAAQJ3AAECAxEEBSExBhJBUQdhcRMiMoEIFEKRobHBCSMzUvAVYnLRChYk'
  'NOEl8RcYGRomJygpKjU2Nzg5OkNERUZHSElKU1RVVldYWVpjZGVmZ2hpanN0dXZ3eHl6goOE'
  'hYaHiImPkJGSk5SVlpeYmZqio6Slpqeoqaqys7S1tre4ubrCw8TFxsfIycrS09TV1tfY2dri'
  '4+Tl5ufo6ery8/T19vf4+fr/2gAMAwEAAhEDEQA/APp2b9oX4OQTzQT+NNKhnglkhmikW6R4'
  '5Y3KSRupiyroyMrA8ggimf8ADRXwY/6HfSP+/d3/APGaKKAP/9k=',
);

/// Platform channel bridge to Android (`MediaProjection` + `AccessibilityService`)
/// and iOS (`ReplayKit` + `UIPasteboard`), with deterministic pure-Dart fallback
/// for headless Linux `flutter test` interop tests.
class NativeBridge {
  static const MethodChannel _channel = MethodChannel(
    'io.pulsedesk.mobile/native',
  );

  final String? overrideStorageDir;
  final bool recordEvents;
  bool headlessCaptureSimulated = false;
  final List<Map<String, dynamic>> recordedEvents = <Map<String, dynamic>>[];

  NativeBridge({this.overrideStorageDir, bool? recordEvents})
    : recordEvents = recordEvents ?? !(Platform.isAndroid || Platform.isIOS);

  bool get _isMobilePlatform => Platform.isAndroid || Platform.isIOS;

  void _recordEvent(Map<String, dynamic> event) {
    if (!recordEvents) return;
    if (recordedEvents.length >= 256) {
      recordedEvents.removeAt(0);
    }
    recordedEvents.add(event);
  }

  Future<String> _fallbackStorageDir() async {
    if (overrideStorageDir != null && overrideStorageDir!.isNotEmpty) {
      final d = Directory(overrideStorageDir!);
      if (!await d.exists()) {
        await d.create(recursive: true);
      }
      return d.path;
    }
    final home = Platform.environment['HOME'] ?? Directory.systemTemp.path;
    final d = Directory('$home/.pulsedesk-mobile');
    if (!await d.exists()) {
      await d.create(recursive: true);
    }
    return d.path;
  }

  Future<NativePlatformStatus> getPlatformStatus() async {
    if (_isMobilePlatform) {
      try {
        final raw = await _channel.invokeMapMethod<String, dynamic>(
          'getPlatformStatus',
        );
        if (raw != null) {
          final dir = (overrideStorageDir?.isNotEmpty == true)
              ? overrideStorageDir!
              : (raw['storageDir'] ?? await _fallbackStorageDir()).toString();
          return NativePlatformStatus(
            os: (raw['os'] ?? Platform.operatingSystem).toString(),
            hostname: (raw['hostname'] ?? 'PulseDesk-Mobile').toString(),
            storageDir: dir,
            screenCaptureActive: raw['screenCaptureActive'] == true,
            accessibilityActive: raw['accessibilityActive'] == true,
            screenWidth: (raw['screenWidth'] is num)
                ? (raw['screenWidth'] as num).toInt()
                : 1080,
            screenHeight: (raw['screenHeight'] is num)
                ? (raw['screenHeight'] as num).toInt()
                : 2400,
          );
        }
      } catch (_) {}
    }

    return NativePlatformStatus(
      os: Platform.operatingSystem,
      hostname: Platform.localHostname.isNotEmpty
          ? Platform.localHostname
          : 'PulseDesk-Mobile',
      storageDir: await _fallbackStorageDir(),
      screenCaptureActive: headlessCaptureSimulated,
      accessibilityActive: headlessCaptureSimulated,
      screenWidth: 1080,
      screenHeight: 2400,
    );
  }

  Future<bool> requestScreenCapture() async {
    if (_isMobilePlatform) {
      try {
        final ok = await _channel.invokeMethod<bool>('requestScreenCapture');
        return ok == true;
      } catch (_) {
        return false;
      }
    }
    headlessCaptureSimulated = true;
    return true;
  }

  Future<void> stopScreenCapture() async {
    if (_isMobilePlatform) {
      try {
        await _channel.invokeMethod<void>('stopScreenCapture');
      } catch (_) {}
      return;
    }
    headlessCaptureSimulated = false;
  }

  Future<void> openAccessibilitySettings() async {
    if (_isMobilePlatform) {
      try {
        await _channel.invokeMethod<void>('openAccessibilitySettings');
      } catch (_) {}
    }
  }

  Future<CapturedMobileFrame?> captureFrameJpeg(int quality) async {
    if (_isMobilePlatform) {
      try {
        final raw = await _channel.invokeMapMethod<String, dynamic>(
          'captureFrameJpeg',
          {'quality': quality},
        );
        if (raw != null && raw['bytes'] is Uint8List) {
          final bytes = raw['bytes'] as Uint8List;
          if (bytes.isNotEmpty) {
            return CapturedMobileFrame(
              jpegBytes: bytes,
              width: (raw['width'] is num) ? (raw['width'] as num).toInt() : 720,
              height: (raw['height'] is num)
                  ? (raw['height'] as num).toInt()
                  : 1600,
            );
          }
        }
      } catch (_) {}
      return null;
    }

    if (!headlessCaptureSimulated) return null;
    return CapturedMobileFrame(
      jpegBytes: _fallbackTestJpeg,
      width: 720,
      height: 1600,
    );
  }

  Future<void> injectTouch({
    required String op,
    required double nx,
    required double ny,
    required String button,
    required double deltaY,
  }) async {
    final args = <String, dynamic>{
      'op': op,
      'nx': nx.clamp(0.0, 1.0),
      'ny': ny.clamp(0.0, 1.0),
      'button': button,
      'deltaY': deltaY,
    };
    _recordEvent({'kind': 'touch', ...args});
    if (_isMobilePlatform) {
      try {
        await _channel.invokeMethod<void>('injectTouch', args);
      } catch (_) {}
    }
  }

  Future<void> injectKey({
    required String op,
    required String key,
    required String text,
  }) async {
    final args = <String, dynamic>{'op': op, 'key': key, 'text': text};
    _recordEvent({'kind': 'key', ...args});
    if (_isMobilePlatform) {
      try {
        await _channel.invokeMethod<void>('injectKey', args);
      } catch (_) {}
    }
  }

  Future<void> injectShortcut(String action) async {
    _recordEvent({'kind': 'shortcut', 'action': action});
    if (_isMobilePlatform) {
      try {
        await _channel.invokeMethod<void>('injectShortcut', {'action': action});
      } catch (_) {}
    }
  }

  Future<bool> setClipboard(String text) async {
    _recordEvent({'kind': 'clipboard', 'text': text});
    try {
      await Clipboard.setData(ClipboardData(text: text));
      return true;
    } catch (_) {
      if (_isMobilePlatform) {
        try {
          await _channel.invokeMethod<void>('setClipboard', {'text': text});
          return true;
        } catch (_) {}
      }
      return !_isMobilePlatform;
    }
  }
}
