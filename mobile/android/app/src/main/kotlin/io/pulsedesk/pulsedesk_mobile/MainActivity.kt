package io.pulsedesk.pulsedesk_mobile

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.media.projection.MediaProjectionManager
import android.os.Build
import android.provider.Settings
import android.util.DisplayMetrics
import android.view.WindowManager
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel
import kotlin.math.max

class MainActivity : FlutterActivity() {
    companion object {
        private const val CHANNEL_NAME = "io.pulsedesk.mobile/native"
        private const val REQ_MEDIA_PROJECTION = 21117
    }

    private var pendingCaptureResult: MethodChannel.Result? = null

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)

        MethodChannel(flutterEngine.dartExecutor.binaryMessenger, CHANNEL_NAME)
            .setMethodCallHandler { call, result ->
                when (call.method) {
                    "getPlatformStatus" -> {
                        val (w, h) = queryScreenSize()
                        val model = listOfNotNull(Build.MANUFACTURER, Build.MODEL)
                            .joinToString(" ")
                            .trim()
                            .ifEmpty { "Android-Phone" }
                        result.success(
                            mapOf(
                                "os" to "android",
                                "hostname" to model,
                                "storageDir" to filesDir.absolutePath,
                                "screenCaptureActive" to ScreenCaptureService.isCapturing(),
                                "accessibilityActive" to isAccessibilityEnabled(),
                                "screenWidth" to w,
                                "screenHeight" to h,
                            )
                        )
                    }

                    "requestScreenCapture" -> {
                        if (ScreenCaptureService.isCapturing()) {
                            result.success(true)
                        } else if (pendingCaptureResult != null) {
                            result.success(false)
                        } else {
                            try {
                                val mpm = getSystemService(Context.MEDIA_PROJECTION_SERVICE)
                                    as MediaProjectionManager
                                pendingCaptureResult = result
                                @Suppress("DEPRECATION")
                                startActivityForResult(
                                    mpm.createScreenCaptureIntent(),
                                    REQ_MEDIA_PROJECTION
                                )
                            } catch (_: Throwable) {
                                pendingCaptureResult = null
                                result.success(false)
                            }
                        }
                    }

                    "stopScreenCapture" -> {
                        val stopIntent = Intent(this, ScreenCaptureService::class.java).apply {
                            action = ScreenCaptureService.ACTION_STOP
                        }
                        try {
                            startService(stopIntent)
                        } catch (_: Throwable) {
                        }
                        result.success(null)
                    }

                    "openAccessibilitySettings" -> {
                        try {
                            val intent = Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS).apply {
                                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                            }
                            startActivity(intent)
                        } catch (_: Throwable) {
                        }
                        result.success(null)
                    }

                    "captureFrameJpeg" -> {
                        val q = call.argument<Int>("quality") ?: 65
                        val frame = ScreenCaptureService.grabLatestFrame(q)
                        if (frame != null && frame.bytes.isNotEmpty()) {
                            result.success(
                                mapOf(
                                    "bytes" to frame.bytes,
                                    "width" to frame.width,
                                    "height" to frame.height,
                                )
                            )
                        } else {
                            result.success(null)
                        }
                    }

                    "injectTouch" -> {
                        val op = call.argument<String>("op") ?: "click"
                        val nx = call.argument<Double>("nx") ?: 0.0
                        val ny = call.argument<Double>("ny") ?: 0.0
                        val button = call.argument<String>("button") ?: "left"
                        val deltaY = call.argument<Double>("deltaY") ?: 0.0
                        PulseDeskAccessibilityService.instance
                            ?.injectTouch(op, nx, ny, button, deltaY)
                        result.success(null)
                    }

                    "injectKey" -> {
                        val op = call.argument<String>("op") ?: "press"
                        val key = call.argument<String>("key") ?: ""
                        val text = call.argument<String>("text") ?: ""
                        PulseDeskAccessibilityService.instance
                            ?.injectKey(op, key, text)
                        result.success(null)
                    }

                    "injectShortcut" -> {
                        val action = call.argument<String>("action") ?: ""
                        PulseDeskAccessibilityService.instance
                            ?.injectShortcut(action)
                        result.success(null)
                    }

                    "setClipboard" -> {
                        val text = call.argument<String>("text") ?: ""
                        try {
                            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                            cm.setPrimaryClip(ClipData.newPlainText("PulseDesk", text))
                        } catch (_: Throwable) {
                        }
                        result.success(null)
                    }

                    else -> result.notImplemented()
                }
            }
    }

    @Suppress("DEPRECATION")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == REQ_MEDIA_PROJECTION) {
            val cb = pendingCaptureResult
            pendingCaptureResult = null
            if (resultCode == Activity.RESULT_OK && data != null) {
                ScreenCaptureService.pendingStartCallback = { ok ->
                    runOnUiThread { cb?.success(ok) }
                }
                val svcIntent = Intent(this, ScreenCaptureService::class.java).apply {
                    action = ScreenCaptureService.ACTION_START
                    putExtra(ScreenCaptureService.EXTRA_RESULT_CODE, resultCode)
                    putExtra(ScreenCaptureService.EXTRA_RESULT_DATA, data)
                }
                try {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                        startForegroundService(svcIntent)
                    } else {
                        startService(svcIntent)
                    }
                } catch (_: Throwable) {
                    ScreenCaptureService.pendingStartCallback = null
                    cb?.success(false)
                }
            } else {
                cb?.success(false)
            }
        }
    }

    private fun isAccessibilityEnabled(): Boolean {
        if (PulseDeskAccessibilityService.isRunning()) return true
        return try {
            val enabled = Settings.Secure.getString(
                contentResolver,
                Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES
            ) ?: return false
            val target = "$packageName/${PulseDeskAccessibilityService::class.java.name}"
            val shortTarget = "$packageName/.${PulseDeskAccessibilityService::class.java.simpleName}"
            enabled.contains(target, ignoreCase = true) ||
                enabled.contains(shortTarget, ignoreCase = true)
        } catch (_: Throwable) {
            false
        }
    }

    private fun queryScreenSize(): Pair<Int, Int> {
        PulseDeskAccessibilityService.instance?.let { return it.getScreenSize() }
        val wm = getSystemService(Context.WINDOW_SERVICE) as WindowManager
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val bounds = wm.currentWindowMetrics.bounds
            return Pair(max(320, bounds.width()), max(320, bounds.height()))
        }
        val dm = DisplayMetrics()
        @Suppress("DEPRECATION")
        wm.defaultDisplay.getRealMetrics(dm)
        return Pair(max(320, dm.widthPixels), max(320, dm.heightPixels))
    }
}
