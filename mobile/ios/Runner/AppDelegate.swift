import CoreImage
import CoreMedia
import Flutter
import ReplayKit
import UIKit

@main
@objc class AppDelegate: FlutterAppDelegate, FlutterImplicitEngineDelegate {
  private let ciContext = CIContext(options: [.useSoftwareRenderer: false])
  private let encodeQueue = DispatchQueue(
    label: "io.pulsedesk.mobile.replaykit.encode",
    qos: .userInitiated
  )
  private let frameLock = NSLock()
  private var latestSampleBuffer: CMSampleBuffer?
  private var rawSampleSeq: UInt64 = 0
  private var cachedJpeg: Data?
  private var cachedWidth: Int = 0
  private var cachedHeight: Int = 0
  private var encodedSeq: UInt64 = 0
  private var encodedQualityPct: Int = -1
  private var isCapturingScreen: Bool = false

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

  private func queryOrientedScreenPixels() -> (Int, Int) {
    if let windowScene = UIApplication.shared.connectedScenes
      .compactMap({ $0 as? UIWindowScene })
      .first
    {
      let screen = windowScene.screen
      let bounds = screen.bounds
      let scale = screen.scale
      return (
        max(320, Int((bounds.width * scale).rounded())),
        max(320, Int((bounds.height * scale).rounded()))
      )
    }
    let bounds = UIScreen.main.bounds
    let scale = UIScreen.main.scale
    return (
      max(320, Int((bounds.width * scale).rounded())),
      max(320, Int((bounds.height * scale).rounded()))
    )
  }

  private func handleMethodCall(call: FlutterMethodCall, result: @escaping FlutterResult) {
    switch call.method {
    case "getPlatformStatus":
      let docs = NSSearchPathForDirectoriesInDomains(.documentDirectory, .userDomainMask, true)
        .first ?? NSTemporaryDirectory()
      let (screenW, screenH) = queryOrientedScreenPixels()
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
      var qPct = 65
      if let args = call.arguments as? [String: Any], let q = args["quality"] as? Int {
        qPct = min(92, max(25, q))
      }
      encodeLatestReplayKitFrame(qualityPct: qPct, result: result)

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

  private func encodeLatestReplayKitFrame(qualityPct: Int, result: @escaping FlutterResult) {
    encodeQueue.async { [weak self] in
      guard let self = self else {
        DispatchQueue.main.async { result(nil) }
        return
      }

      self.frameLock.lock()
      let sample = self.latestSampleBuffer
      let seq = self.rawSampleSeq
      if let cached = self.cachedJpeg,
        !cached.isEmpty,
        seq > 0,
        self.encodedSeq == seq,
        abs(self.encodedQualityPct - qualityPct) <= 2,
        self.cachedWidth > 0,
        self.cachedHeight > 0
      {
        let w = self.cachedWidth
        let h = self.cachedHeight
        self.frameLock.unlock()
        DispatchQueue.main.async {
          result([
            "bytes": FlutterStandardTypedData(bytes: cached),
            "width": w,
            "height": h,
          ])
        }
        return
      }
      self.frameLock.unlock()

      guard let sampleBuffer = sample,
        let pixelBuffer = CMSampleBufferGetImageBuffer(sampleBuffer)
      else {
        DispatchQueue.main.async { result(nil) }
        return
      }

      var outData: Data?
      var outW = 0
      var outH = 0

      autoreleasepool {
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
        let qFloat = CGFloat(qualityPct) / 100.0
        if let jpg = uiImg.jpegData(compressionQuality: qFloat), !jpg.isEmpty {
          outData = jpg
          outW = Int(extent.width)
          outH = Int(extent.height)
        }
      }

      if let bytes = outData, outW > 0, outH > 0 {
        self.frameLock.lock()
        self.cachedJpeg = bytes
        self.cachedWidth = outW
        self.cachedHeight = outH
        self.encodedSeq = seq
        self.encodedQualityPct = qualityPct
        self.frameLock.unlock()

        DispatchQueue.main.async {
          result([
            "bytes": FlutterStandardTypedData(bytes: bytes),
            "width": outW,
            "height": outH,
          ])
        }
      } else {
        DispatchQueue.main.async { result(nil) }
      }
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
        guard CMSampleBufferGetImageBuffer(sampleBuffer) != nil else { return }
        self.frameLock.lock()
        self.latestSampleBuffer = sampleBuffer
        self.rawSampleSeq &+= 1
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
    let clearBuffers = { [weak self] in
      guard let self = self else { return }
      self.isCapturingScreen = false
      self.frameLock.lock()
      self.latestSampleBuffer = nil
      self.cachedJpeg = nil
      self.rawSampleSeq = 0
      self.encodedSeq = 0
      self.frameLock.unlock()
    }

    if !recorder.isRecording {
      clearBuffers()
      result(nil)
      return
    }
    recorder.stopCapture { _ in
      DispatchQueue.main.async {
        clearBuffers()
        result(nil)
      }
    }
  }
}
