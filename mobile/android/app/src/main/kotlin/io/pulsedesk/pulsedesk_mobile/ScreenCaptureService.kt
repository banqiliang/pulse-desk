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
import android.view.WindowManager
import java.io.ByteArrayOutputStream
import java.util.concurrent.atomic.AtomicReference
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
        private var currentQuality = 65

        private val latestFrame = AtomicReference<CapturedJpegFrame?>(null)

        @Volatile
        var pendingStartCallback: ((Boolean) -> Unit)? = null

        fun isCapturing(): Boolean = running

        fun grabLatestFrame(quality: Int): CapturedJpegFrame? {
            currentQuality = quality.coerceIn(25, 92)
            return latestFrame.get()
        }
    }

    private var projection: MediaProjection? = null
    private var virtualDisplay: VirtualDisplay? = null
    private var imageReader: ImageReader? = null
    private var captureThread: HandlerThread? = null
    private var captureHandler: Handler? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                stopCaptureInternal()
                stopForeground(true)
                stopSelf()
                return START_NOT_STICKY
            }
            ACTION_START -> {
                promoteToForeground()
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
                        stopForeground(true)
                        stopSelf()
                    }
                } else {
                    pendingStartCallback?.invoke(false)
                    pendingStartCallback = null
                    stopForeground(true)
                    stopSelf()
                }
            }
        }
        return START_NOT_STICKY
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
            val bounds = wm.currentWindowMetrics.bounds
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
                    stopForeground(true)
                    stopSelf()
                }
            }, handler)

            val (rawW, rawH, dpi) = queryPhysicalDisplay()
            val maxEdge = 1280.0
            val longEdge = max(rawW, rawH).toDouble()
            val scale = if (longEdge > maxEdge) maxEdge / longEdge else 1.0
            val capW = max(160, ((rawW * scale).roundToInt() / 2) * 2)
            val capH = max(160, ((rawH * scale).roundToInt() / 2) * 2)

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
                        val buffer = planes[0].buffer
                        val pixelStride = planes[0].pixelStride
                        val rowStride = planes[0].rowStride
                        val rowPadding = rowStride - pixelStride * capW
                        val strideWidth = capW + if (pixelStride > 0) rowPadding / pixelStride else 0

                        val fullBmp = Bitmap.createBitmap(
                            max(capW, strideWidth),
                            capH,
                            Bitmap.Config.ARGB_8888
                        )
                        buffer.rewind()
                        fullBmp.copyPixelsFromBuffer(buffer)

                        val cleanBmp = if (fullBmp.width != capW) {
                            Bitmap.createBitmap(fullBmp, 0, 0, capW, capH)
                        } else {
                            fullBmp
                        }

                        val baos = ByteArrayOutputStream(48 * 1024)
                        cleanBmp.compress(
                            Bitmap.CompressFormat.JPEG,
                            currentQuality.coerceIn(25, 92),
                            baos
                        )
                        latestFrame.set(CapturedJpegFrame(baos.toByteArray(), capW, capH))

                        if (cleanBmp !== fullBmp) {
                            cleanBmp.recycle()
                        }
                        fullBmp.recycle()
                    }
                } catch (_: Throwable) {
                } finally {
                    try {
                        img.close()
                    } catch (_: Throwable) {
                    }
                }
            }, handler)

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

            projection = mp
            virtualDisplay = vd
            imageReader = reader
            captureThread = thread
            captureHandler = handler
            running = true
            true
        } catch (_: Throwable) {
            stopCaptureInternal()
            false
        }
    }

    private fun stopCaptureInternal() {
        running = false
        latestFrame.set(null)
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

        try {
            captureThread?.quitSafely()
        } catch (_: Throwable) {
        }
        captureThread = null
        captureHandler = null
    }

    override fun onDestroy() {
        stopCaptureInternal()
        super.onDestroy()
    }
}
