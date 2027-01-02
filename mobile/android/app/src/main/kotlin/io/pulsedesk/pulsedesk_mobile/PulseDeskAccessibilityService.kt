package io.pulsedesk.pulsedesk_mobile

import android.accessibilityservice.AccessibilityService
import android.accessibilityservice.GestureDescription
import android.content.Context
import android.content.Intent
import android.graphics.Path
import android.os.Build
import android.os.Bundle
import android.util.DisplayMetrics
import android.view.WindowManager
import android.view.accessibility.AccessibilityEvent
import android.view.accessibility.AccessibilityNodeInfo
import kotlin.math.hypot
import kotlin.math.max

class PulseDeskAccessibilityService : AccessibilityService() {
    companion object {
        @Volatile
        var instance: PulseDeskAccessibilityService? = null
            private set

        fun isRunning(): Boolean = instance != null
    }

    private var pointerDown = false
    private var downX = 0f
    private var downY = 0f
    private var lastMoveX = 0f
    private var lastMoveY = 0f
    private var downButton = "left"
    private var downAtMs = 0L

    override fun onServiceConnected() {
        super.onServiceConnected()
        instance = this
    }

    override fun onAccessibilityEvent(event: AccessibilityEvent?) {
        // Event stream kept minimal; used only so findFocus works reliably across windows.
    }

    override fun onInterrupt() {}

    override fun onUnbind(intent: Intent?): Boolean {
        if (instance === this) {
            instance = null
        }
        return super.onUnbind(intent)
    }

    override fun onDestroy() {
        if (instance === this) {
            instance = null
        }
        super.onDestroy()
    }

    fun getScreenSize(): Pair<Int, Int> {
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

    private fun toScreenPoint(nx: Double, ny: Double): Pair<Float, Float> {
        val (w, h) = getScreenSize()
        val x = (nx.coerceIn(0.0, 1.0) * (w - 1)).toFloat().coerceIn(1f, (w - 2).toFloat())
        val y = (ny.coerceIn(0.0, 1.0) * (h - 1)).toFloat().coerceIn(1f, (h - 2).toFloat())
        return Pair(x, y)
    }

    private fun dispatchTap(x: Float, y: Float, durationMs: Long) {
        val path = Path().apply { moveTo(x, y) }
        val stroke = GestureDescription.StrokeDescription(path, 0L, durationMs)
        val gesture = GestureDescription.Builder().addStroke(stroke).build()
        dispatchGesture(gesture, null, null)
    }

    private fun dispatchDoubleTap(x: Float, y: Float) {
        val p1 = Path().apply { moveTo(x, y) }
        val p2 = Path().apply { moveTo(x, y) }
        val s1 = GestureDescription.StrokeDescription(p1, 0L, 40L)
        val s2 = GestureDescription.StrokeDescription(p2, 110L, 40L)
        val gesture = GestureDescription.Builder()
            .addStroke(s1)
            .addStroke(s2)
            .build()
        dispatchGesture(gesture, null, null)
    }

    private fun dispatchSwipe(x0: Float, y0: Float, x1: Float, y1: Float, durationMs: Long) {
        val path = Path().apply {
            moveTo(x0, y0)
            lineTo(x1, y1)
        }
        val stroke = GestureDescription.StrokeDescription(path, 0L, durationMs.coerceIn(60L, 900L))
        val gesture = GestureDescription.Builder().addStroke(stroke).build()
        dispatchGesture(gesture, null, null)
    }

    fun injectTouch(op: String, nx: Double, ny: Double, button: String, deltaY: Double) {
        val (x, y) = toScreenPoint(nx, ny)
        when (op) {
            "click" -> {
                pointerDown = false
                if (button == "right") {
                    dispatchTap(x, y, 560L)
                } else {
                    dispatchTap(x, y, 48L)
                }
            }
            "dblclick" -> {
                pointerDown = false
                dispatchDoubleTap(x, y)
            }
            "down" -> {
                pointerDown = true
                downX = x
                downY = y
                lastMoveX = x
                lastMoveY = y
                downButton = button
                downAtMs = System.currentTimeMillis()
            }
            "move" -> {
                if (pointerDown) {
                    lastMoveX = x
                    lastMoveY = y
                }
            }
            "up" -> {
                if (!pointerDown) return
                pointerDown = false
                val dist = hypot((x - downX).toDouble(), (y - downY).toDouble())
                val heldMs = (System.currentTimeMillis() - downAtMs).coerceAtLeast(45L)
                if (dist > 14.0) {
                    dispatchSwipe(downX, downY, x, y, heldMs.coerceIn(140L, 650L))
                } else if (downButton == "right" || heldMs >= 500L) {
                    dispatchTap(x, y, 560L)
                } else {
                    dispatchTap(x, y, 48L)
                }
            }
            "wheel" -> {
                val (_, screenH) = getScreenSize()
                val span = (screenH * 0.22f).coerceIn(140f, 420f)
                val startY: Float
                val endY: Float
                if (deltaY >= 0) {
                    // Scroll content down -> finger swipes upward
                    startY = (y + span * 0.5f).coerceIn(10f, (screenH - 10).toFloat())
                    endY = (y - span * 0.5f).coerceIn(10f, (screenH - 10).toFloat())
                } else {
                    // Scroll content up -> finger swipes downward
                    startY = (y - span * 0.5f).coerceIn(10f, (screenH - 10).toFloat())
                    endY = (y + span * 0.5f).coerceIn(10f, (screenH - 10).toFloat())
                }
                dispatchSwipe(x, startY, x, endY, 170L)
            }
        }
    }

    fun injectShortcut(action: String) {
        when (action) {
            "android_back", "esc" -> performGlobalAction(GLOBAL_ACTION_BACK)
            "android_home", "win_d", "show_desktop" -> performGlobalAction(GLOBAL_ACTION_HOME)
            "android_recents", "alt_tab", "task_mgr" -> performGlobalAction(GLOBAL_ACTION_RECENTS)
            "android_notifications" -> performGlobalAction(GLOBAL_ACTION_NOTIFICATIONS)
            "lock_screen" -> {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                    performGlobalAction(GLOBAL_ACTION_LOCK_SCREEN)
                }
            }
            "ctrl_v" -> {
                findFocusedEditableNode()?.performAction(AccessibilityNodeInfo.ACTION_PASTE)
            }
            "ctrl_c" -> {
                findFocusedEditableNode()?.performAction(AccessibilityNodeInfo.ACTION_COPY)
            }
        }
    }

    private fun findFocusedEditableNode(): AccessibilityNodeInfo? {
        val root = rootInActiveWindow ?: return null
        val focused = root.findFocus(AccessibilityNodeInfo.FOCUS_INPUT)
        if (focused != null && focused.isEditable) {
            return focused
        }
        return findFirstEditableRecursive(root)
    }

    private fun findFirstEditableRecursive(node: AccessibilityNodeInfo?): AccessibilityNodeInfo? {
        if (node == null) return null
        if (node.isEditable && node.isFocused) return node
        for (i in 0 until node.childCount) {
            val found = findFirstEditableRecursive(node.getChild(i))
            if (found != null) return found
        }
        return null
    }

    fun injectKey(op: String, key: String, text: String) {
        if (op == "up") return
        if (op == "text" && text.isNotEmpty()) {
            appendTextToFocusedInput(text)
            return
        }
        when (key) {
            "Escape", "GoBack" -> performGlobalAction(GLOBAL_ACTION_BACK)
            "Home" -> performGlobalAction(GLOBAL_ACTION_HOME)
            "Backspace", "Delete" -> backspaceFocusedInput()
            "Enter" -> {
                val node = findFocusedEditableNode()
                if (node != null && Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                    val ok = node.performAction(
                        AccessibilityNodeInfo.AccessibilityAction.ACTION_IME_ENTER.id
                    )
                    if (!ok) appendTextToFocusedInput("\n")
                } else {
                    appendTextToFocusedInput("\n")
                }
            }
            " " -> appendTextToFocusedInput(" ")
            else -> {
                if (key.length == 1) {
                    appendTextToFocusedInput(key)
                } else if (text.isNotEmpty()) {
                    appendTextToFocusedInput(text)
                }
            }
        }
    }

    private fun currentEditableText(node: AccessibilityNodeInfo): String {
        if (node.isShowingHintText) return ""
        return node.text?.toString() ?: ""
    }

    private fun appendTextToFocusedInput(addition: String) {
        val node = findFocusedEditableNode() ?: return
        val existing = currentEditableText(node)
        val args = Bundle().apply {
            putCharSequence(
                AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE,
                existing + addition
            )
        }
        node.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args)
    }

    private fun backspaceFocusedInput() {
        val node = findFocusedEditableNode() ?: return
        val existing = currentEditableText(node)
        if (existing.isEmpty()) return
        val next = existing.substring(0, existing.length - 1)
        val args = Bundle().apply {
            putCharSequence(
                AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE,
                next
            )
        }
        node.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, args)
    }
}
