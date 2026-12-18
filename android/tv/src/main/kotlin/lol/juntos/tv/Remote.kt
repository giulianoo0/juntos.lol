package lol.juntos.tv

import android.view.KeyEvent

/** The remote, read as what it asks for (web/src/tv/keys.ts). */
enum class RemoteAction { Up, Down, Left, Right, Enter, Back, PlayPause, Play, Pause, Forward, Rewind, Menu }

fun remoteAction(keyCode: Int): RemoteAction? = when (keyCode) {
    KeyEvent.KEYCODE_DPAD_UP -> RemoteAction.Up
    KeyEvent.KEYCODE_DPAD_DOWN -> RemoteAction.Down
    KeyEvent.KEYCODE_DPAD_LEFT -> RemoteAction.Left
    KeyEvent.KEYCODE_DPAD_RIGHT -> RemoteAction.Right
    KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.KEYCODE_ENTER, KeyEvent.KEYCODE_NUMPAD_ENTER, KeyEvent.KEYCODE_BUTTON_A -> RemoteAction.Enter
    KeyEvent.KEYCODE_BACK, KeyEvent.KEYCODE_ESCAPE, KeyEvent.KEYCODE_BUTTON_B -> RemoteAction.Back
    KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE, KeyEvent.KEYCODE_HEADSETHOOK, KeyEvent.KEYCODE_SPACE -> RemoteAction.PlayPause
    KeyEvent.KEYCODE_MEDIA_PLAY -> RemoteAction.Play
    KeyEvent.KEYCODE_MEDIA_PAUSE, KeyEvent.KEYCODE_MEDIA_STOP -> RemoteAction.Pause
    KeyEvent.KEYCODE_MEDIA_FAST_FORWARD, KeyEvent.KEYCODE_MEDIA_SKIP_FORWARD, KeyEvent.KEYCODE_MEDIA_NEXT -> RemoteAction.Forward
    KeyEvent.KEYCODE_MEDIA_REWIND, KeyEvent.KEYCODE_MEDIA_SKIP_BACKWARD, KeyEvent.KEYCODE_MEDIA_PREVIOUS -> RemoteAction.Rewind
    KeyEvent.KEYCODE_MENU, KeyEvent.KEYCODE_PROG_RED, KeyEvent.KEYCODE_INFO, KeyEvent.KEYCODE_SETTINGS -> RemoteAction.Menu
    else -> null
}

/** The transport keys, which go to the media wherever the focus is. */
val RemoteAction.isMedia: Boolean
    get() = this == RemoteAction.PlayPause || this == RemoteAction.Play || this == RemoteAction.Pause ||
        this == RemoteAction.Forward || this == RemoteAction.Rewind
