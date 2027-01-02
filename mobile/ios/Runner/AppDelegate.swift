import CoreImage
import CoreMedia
import Flutter
import ReplayKit
import UIKit

@main
@objc class AppDelegate: FlutterAppDelegate, FlutterImplicitEngineDelegate {
  private let ciContext = CIContext(options: nil)
  private let frameLock = NSLock()
  private var latestJpeg: Data?
  private var latestWidth: Int = 0
  private var latestHeight: Int = 0
  private var isCapturingScreen: Bool = false
  private var captureQuality: CGFloat = 0.65

  override func application(
    _ application: UIApplication,
    didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]?
  ) -> Bool {
    return super.application(application, didFinishLaunchingWithOptions: launchOptions)
  }

  func didInitializeImplicitFlutterEngine(_ engineBridge: FlutterImplicitEngineBridge) {
    GeneratedPluginRegistrant.register(with: engineBridge.pluginRegistry)

    guard let registrar = engineBridge.pluginRegistry.registrar(forPlugin: "PulseDeskNativePlugin")
    else {
      return
    }

    let channel = FlutterMethodChannel(
      name: "io.pulsedesk.mobile/native",
      binaryMessenger: registrar.messenger()
    )

    channel.setMethodCallHandler { [weak self] call, result in
      guard let self = self else {
        result(nil)
        return
      }
      self.handleMethodCall(call: call, result: result)
    }
  }

  private func handleMethodCall(call: FlutterMethodCall, result: @escaping FlutterResult) {
    switch call.method {
    case "getPlatformStatus":
      let docs = NSSearchPathForDirectoriesInDomains(.documentDirectory, .userDomainMask, true)
        .first ?? NSTemporaryDirectory()
      let bounds = UIScreen.main.nativeBounds
      let screenW = max(320, Int(bounds.width))
      let screenH = max(320, Int(bounds.height))
      result([
        "os": "ios",
        "hostname": UIDevice.current.name,
        "storageDir": docs,
        "screenCaptureActive": isCapturingScreen && RPScreenRecorder.shared().isRecording,
        "accessibilityActive": false,
        "screenWidth": screenW,
        "screenHeight": screenH,
      ])

    case "requestScreenCapture":
      startReplayKitCapture(result: result)

    case "stopScreenCapture":
      stopReplayKitCapture(result: result)

    case "openAccessibilitySettings":
      if let url = URL(string: UIApplication.openSettingsURLString) {
        UIApplication.shared.open(url, options: [:], completionHandler: nil)
      }
      result(nil)

    case "captureFrameJpeg":
      if let args = call.arguments as? [String: Any], let q = args["quality"] as? Int {
        captureQuality = CGFloat(min(92, max(25, q))) / 100.0
      }
      frameLock.lock()
      let data = latestJpeg
      let w = latestWidth
      let h = latestHeight
      frameLock.unlock()

      if let bytes = data, !bytes.isEmpty, w > 0, h > 0 {
        result([
          "bytes": FlutterStandardTypedData(bytes: bytes),
          "width": w,
          "height": h,
        ])
      } else {
        result(nil)
      }

    case "setClipboard":
      if let args = call.arguments as? [String: Any], let txt = args["text"] as? String {
        UIPasteboard.general.string = txt
      }
      result(nil)

    case "injectTouch", "injectKey", "injectShortcut":
      // iOS system sandbox permits screen broadcast & E2EE file inbox; global cross-app touch synthesis is restricted by iOS.
      result(nil)

    default:
      result(FlutterMethodNotImplemented)
    }
  }

  private func startReplayKitCapture(result: @escaping FlutterResult) {
    let recorder = RPScreenRecorder.shared()
    if recorder.isRecording && isCapturingScreen {
      result(true)
      return
    }
    guard recorder.isAvailable else {
      result(false)
      return
    }
    recorder.isMicrophoneEnabled = false
    recorder.startCapture(
      handler: { [weak self] sampleBuffer, bufferType, error in
        guard let self = self, error == nil, bufferType == .video else { return }
        guard let pixelBuffer = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }

        let rawW = CVPixelBufferGetWidth(pixelBuffer)
        let rawH = CVPixelBufferGetHeight(pixelBuffer)
        guard rawW > 0, rawH > 0 else { return }

        var ciImage = CIImage(cvPixelBuffer: pixelBuffer)
        let maxEdge: CGFloat = 1280.0
        let longEdge = CGFloat(max(rawW, rawH))
        if longEdge > maxEdge {
          let scale = maxEdge / longEdge
          ciImage = ciImage.transformed(by: CGAffineTransform(scaleX: scale, y: scale))
        }

        let extent = ciImage.extent.integral
        guard extent.width > 0, extent.height > 0,
          let cgImg = self.ciContext.createCGImage(ciImage, from: extent)
        else { return }

        let uiImg = UIImage(cgImage: cgImg)
        guard let jpg = uiImg.jpegData(compressionQuality: self.captureQuality) else { return }

        self.frameLock.lock()
        self.latestJpeg = jpg
        self.latestWidth = Int(extent.width)
        self.latestHeight = Int(extent.height)
        self.frameLock.unlock()
      },
      completionHandler: { [weak self] error in
        DispatchQueue.main.async {
          let ok = (error == nil)
          self?.isCapturingScreen = ok
          result(ok)
        }
      }
    )
  }

  private func stopReplayKitCapture(result: @escaping FlutterResult) {
    let recorder = RPScreenRecorder.shared()
    if !recorder.isRecording {
      isCapturingScreen = false
      frameLock.lock()
      latestJpeg = nil
      frameLock.unlock()
      result(nil)
      return
    }
    recorder.stopCapture { [weak self] _ in
      DispatchQueue.main.async {
        self?.isCapturingScreen = false
        self?.frameLock.lock()
        self?.latestJpeg = nil
        self?.frameLock.unlock()
        result(nil)
      }
    }
  }
}
