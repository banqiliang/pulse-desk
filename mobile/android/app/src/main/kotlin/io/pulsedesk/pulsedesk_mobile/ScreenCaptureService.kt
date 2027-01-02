package io.pulsedesk.pulsedesk_mobile

import android.app.Activity
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.graphics.Bitmap
import android.graphics.PixelFormat
import android.hardware.display.DisplayManager
import android.hardware.display.VirtualDisplay
import android.media.ImageReader
import android.media.projection.MediaProjection
import android.media.projection.MediaProjectionManager
import android.os.Build
import android.os.Handler
import android.os.HandlerThread
import android.os.IBinder
import android.util.DisplayMetrics
import android.view.Display
import android.view.WindowManager
import java.io.ByteArrayOutputStream
import kotlin.math.abs
import kotlin.math.max
import kotlin.math.roundToInt

data class CapturedJpegFrame(
    val bytes: ByteArray,
    val width: Int,
    val height: Int,
)

class ScreenCaptureService : Service() {
    companion object {
        private const val CHANNEL_ID = "pulsedesk_screen_share"
        private const val NOTIF_ID = 21116
        const val EXTRA_RESULT_CODE = "result_code"
        const val EXTRA_RESULT_DATA = "result_data"
        const val ACTION_START = "io.pulsedesk.mobile.START_CAPTURE"
        const val ACTION_STOP = "io.pulsedesk.mobile.STOP_CAPTURE"

        @Volatile
        private var running = false

        @Volatile
        private var activeService: ScreenCaptureService? = null

        @Volatile
        var pendingStartCallback: ((Boolean) -> Unit)? = null

        fun isCapturing(): Boolean = running && activeService != null

        fun grabLatestFrameAsync(quality: Int, callback: (CapturedJpegFrame?) -> Unit) {
            val svc = activeService
            val handler = svc?.captureHandler
            if (!running || svc == null || handler == null) {
                callback(null)
                return
            }
            val clampedQ = quality.coerceIn(25, 92)
            val posted = handler.post {
                val frame = svc.encodeLatestOnCaptureThread(clampedQ)
                callback(frame)
            }
            if (!posted) {
                callback(null)
            }
        }
    }

    private var projection: MediaProjection? = null
    private var virtualDisplay: VirtualDisplay? = null
    private var imageReader: ImageReader? = null
    private var captureThread: HandlerThread? = null
    private var captureHandler: Handler? = null
    private var displayListener: DisplayManager.DisplayListener? = null

    private var currentCapW = 0
    private var currentCapH = 0
    private var currentDpi = 0

    //Capture-thread owned reusable buffers (zero JPEG CPU when no controller polls frames)
    private var rawBitmap: Bitmap? = null
    private var rawCropW = 0
    private var rawCropH = 0
    private var rawFrameSeq = 0L

    private var cachedJpeg: CapturedJpegFrame? = null
    private var encodedSeq = -1L
    private var encodedQuality = -1
    private val reusableBaos = ByteArrayOutputStream(64 * 1024)

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                stopCaptureInternal()
                stopForegroundCompat()
                stopSelf()
                return START_NOT_STICKY
            }
            ACTION_START -> {
                val fgOk = try {
                    promoteToForeground()
                    true
                } catch (_: Throwable) {
                    false
                }
                if (!fgOk) {
                    pendingStartCallback?.invoke(false)
                    pendingStartCallback = null
                    stopSelf()
                    return START_NOT_STICKY
                }

                val resultCode = intent.getIntExtra(EXTRA_RESULT_CODE, Activity.RESULT_CANCELED)
                @Suppress("DEPRECATION")
                val resultData: Intent? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    intent.getParcelableExtra(EXTRA_RESULT_DATA, Intent::class.java)
                } else {
                    intent.getParcelableExtra(EXTRA_RESULT_DATA)
                }
                if (resultCode == Activity.RESULT_OK && resultData != null) {
                    val ok = startProjection(resultCode, resultData)
                    pendingStartCallback?.invoke(ok)
                    pendingStartCallback = null
                    if (!ok) {
                        stopForegroundCompat()
                        stopSelf()
                    }
                } else {
                    pendingStartCallback?.invoke(false)
                    pendingStartCallback = null
                    stopForegroundCompat()
                    stopSelf()
                }
            }
        }
        return START_NOT_STICKY
    }

    private fun stopForegroundCompat() {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
                stopForeground(STOP_FOREGROUND_REMOVE)
            } else {
                @Suppress("DEPRECATION")
                stopForeground(true)
            }
        } catch (_: Throwable) {
        }
    }

    private fun promoteToForeground() {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val ch = NotificationChannel(
                CHANNEL_ID,
                "PulseDesk 屏幕共享服务",
                NotificationManager.IMPORTANCE_LOW
            )
            ch.description = "PulseDesk 端到端加密远程屏幕画面传输中"
            nm.createNotificationChannel(ch)
        }

        val openIntent = Intent(this, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        val piFlags = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        } else {
            PendingIntent.FLAG_UPDATE_CURRENT
        }
        val contentPi = PendingIntent.getActivity(this, 0, openIntent, piFlags)

        @Suppress("DEPRECATION")
        val builder = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            Notification.Builder(this, CHANNEL_ID)
        } else {
            Notification.Builder(this)
        }

        val notif = builder
            .setContentTitle("PulseDesk 远程被控共享已开启")
            .setContentText("端到端加密传输中，点击返回应用可随时一键断开")
            .setSmallIcon(android.R.drawable.ic_menu_view)
            .setContentIntent(contentPi)
            .setOngoing(true)
            .build()

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                NOTIF_ID,
                notif,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PROJECTION
            )
        } else {
            startForeground(NOTIF_ID, notif)
        }
    }

    private fun queryPhysicalDisplay(): Triple<Int, Int, Int> {
        val wm = getSystemService(Context.WINDOW_SERVICE) as WindowManager
        val dm = resources.displayMetrics
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            val bounds = wm.maximumWindowMetrics.bounds
            return Triple(max(320, bounds.width()), max(320, bounds.height()), dm.densityDpi)
        }
        val outMetrics = DisplayMetrics()
        @Suppress("DEPRECATION")
        wm.defaultDisplay.getRealMetrics(outMetrics)
        return Triple(
            max(320, outMetrics.widthPixels),
            max(320, outMetrics.heightPixels),
            outMetrics.densityDpi
        )
    }

    private fun computeCaptureDimensions(): Triple<Int, Int, Int> {
        val (rawW, rawH, dpi) = queryPhysicalDisplay()
        val maxEdge = 1280.0
        val longEdge = max(rawW, rawH).toDouble()
        val scale = if (longEdge > maxEdge) maxEdge / longEdge else 1.0
        val capW = max(160, ((rawW * scale).roundToInt() / 2) * 2)
        val capH = max(160, ((rawH * scale).roundToInt() / 2) * 2)
        return Triple(capW, capH, dpi)
    }

    private fun createConfiguredReader(capW: Int, capH: Int, handler: Handler): ImageReader {
        val reader = ImageReader.newInstance(capW, capH, PixelFormat.RGBA_8888, 2)
        reader.setOnImageAvailableListener({ ir ->
            val img = try {
                ir.acquireLatestImage()
            } catch (_: Throwable) {
                null
            } ?: return@setOnImageAvailableListener

            try {
                val planes = img.planes
                if (planes.isNotEmpty()) {
                    val imgW = img.width
                    val imgH = img.height
                    val buffer = planes[0].buffer
                    val pixelStride = planes[0].pixelStride
                    val rowStride = planes[0].rowStride
                    val rowPadding = rowStride - pixelStride * imgW
                    val strideWidth = max(imgW, imgW + if (pixelStride > 0) rowPadding / pixelStride else 0)

                    var bmp = rawBitmap
                    if (bmp == null || bmp.isRecycled || bmp.width != strideWidth || bmp.height != imgH) {
                        bmp?.recycle()
                        bmp = Bitmap.createBitmap(strideWidth, imgH, Bitmap.Config.ARGB_8888)
                        rawBitmap = bmp
                    }
                    buffer.rewind()
                    bmp.copyPixelsFromBuffer(buffer)
                    rawCropW = imgW
                    rawCropH = imgH
                    rawFrameSeq++
                }
            } catch (_: Throwable) {
            } finally {
                try {
                    img.close()
                } catch (_: Throwable) {
                }
            }
        }, handler)
        return reader
    }

    private fun encodeLatestOnCaptureThread(quality: Int): CapturedJpegFrame? {
        val src = rawBitmap ?: return null
        if (src.isRecycled || rawFrameSeq == 0L || rawCropW <= 0 || rawCropH <= 0) {
            return null
        }
        val cached = cachedJpeg
        if (cached != null && encodedSeq == rawFrameSeq && abs(encodedQuality - quality) <= 2) {
            return cached
        }

        return try {
            val targetBmp = if (src.width != rawCropW || src.height != rawCropH) {
                Bitmap.createBitmap(src, 0, 0, rawCropW, rawCropH)
            } else {
                src
            }
            reusableBaos.reset()
            targetBmp.compress(Bitmap.CompressFormat.JPEG, quality, reusableBaos)
            val bytes = reusableBaos.toByteArray()
            if (targetBmp !== src) {
                targetBmp.recycle()
            }
            if (bytes.isEmpty()) return null
            val out = CapturedJpegFrame(bytes, rawCropW, rawCropH)
            cachedJpeg = out
            encodedSeq = rawFrameSeq
            encodedQuality = quality
            out
        } catch (_: Throwable) {
            null
        }
    }

    private fun handleOrientationOrSizeChange() {
        val handler = captureHandler ?: return
        val vd = virtualDisplay ?: return
        val (newW, newH, newDpi) = computeCaptureDimensions()
        if (newW == currentCapW && newH == currentCapH && newDpi == currentDpi) {
            return
        }
        try {
            val oldReader = imageReader
            val newReader = createConfiguredReader(newW, newH, handler)
            currentCapW = newW
            currentCapH = newH
            currentDpi = newDpi
            vd.resize(newW, newH, newDpi)
            vd.surface = newReader.surface
            imageReader = newReader
            try {
                oldReader?.setOnImageAvailableListener(null, null)
                oldReader?.close()
            } catch (_: Throwable) {
            }
        } catch (_: Throwable) {
        }
    }

    private fun startProjection(resultCode: Int, resultData: Intent): Boolean {
        stopCaptureInternal()
        return try {
            val mpm = getSystemService(Context.MEDIA_PROJECTION_SERVICE) as MediaProjectionManager
            val mp = mpm.getMediaProjection(resultCode, resultData) ?: return false

            val thread = HandlerThread("PulseDeskCapture").apply { start() }
            val handler = Handler(thread.looper)

            // Mandatory on Android 14+ before createVirtualDisplay
            mp.registerCallback(object : MediaProjection.Callback() {
                override fun onStop() {
                    stopCaptureInternal()
                    stopForegroundCompat()
                    stopSelf()
                }
            }, handler)

            val (capW, capH, dpi) = computeCaptureDimensions()
            currentCapW = capW
            currentCapH = capH
            currentDpi = dpi

            val reader = createConfiguredReader(capW, capH, handler)
            val vd = mp.createVirtualDisplay(
                "PulseDeskVirtualDisplay",
                capW,
                capH,
                dpi,
                DisplayManager.VIRTUAL_DISPLAY_FLAG_AUTO_MIRROR,
                reader.surface,
                null,
                handler
            )

            val dm = getSystemService(Context.DISPLAY_SERVICE) as DisplayManager
            val listener = object : DisplayManager.DisplayListener {
                override fun onDisplayAdded(displayId: Int) {}
                override fun onDisplayRemoved(displayId: Int) {}
                override fun onDisplayChanged(displayId: Int) {
                    if (displayId == Display.DEFAULT_DISPLAY) {
                        handleOrientationOrSizeChange()
                    }
                }
            }
            dm.registerDisplayListener(listener, handler)

            projection = mp
            virtualDisplay = vd
            imageReader = reader
            captureThread = thread
            captureHandler = handler
            displayListener = listener
            activeService = this
            running = true
            true
        } catch (_: Throwable) {
            stopCaptureInternal()
            false
        }
    }

    private fun stopCaptureInternal() {
        running = false
        if (activeService === this) {
            activeService = null
        }

        displayListener?.let { listener ->
            try {
                val dm = getSystemService(Context.DISPLAY_SERVICE) as DisplayManager
                dm.unregisterDisplayListener(listener)
            } catch (_: Throwable) {
            }
        }
        displayListener = null

        try {
            virtualDisplay?.release()
        } catch (_: Throwable) {
        }
        virtualDisplay = null

        try {
            imageReader?.setOnImageAvailableListener(null, null)
            imageReader?.close()
        } catch (_: Throwable) {
        }
        imageReader = null

        try {
            projection?.stop()
        } catch (_: Throwable) {
        }
        projection = null

        val handler = captureHandler
        val thread = captureThread
        captureHandler = null
        captureThread = null

        if (handler != null && thread != null) {
            handler.post {
                try {
                    rawBitmap?.recycle()
                } catch (_: Throwable) {
                }
                rawBitmap = null
                cachedJpeg = null
                rawFrameSeq = 0L
                encodedSeq = -1L
                try {
                    thread.quitSafely()
                } catch (_: Throwable) {
                }
            }
        } else {
            try {
                rawBitmap?.recycle()
            } catch (_: Throwable) {
            }
            rawBitmap = null
            cachedJpeg = null
        }
    }

    override fun onDestroy() {
        stopCaptureInternal()
        super.onDestroy()
    }
}
