package lol.juntos.tv

import android.os.Bundle
import android.view.WindowManager
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import kotlinx.coroutines.launch
import lol.juntos.tv.ui.TvApp
import lol.juntos.update.keepChecking

class TvActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        // A TV in a room plays for a long while untouched: the screen stays on while the app is open.
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        val graph = (application as TvApplication).graph
        lifecycleScope.launch { repeatOnLifecycle(Lifecycle.State.STARTED) { graph.updater.keepChecking() } }
        setContent { TvApp(graph, onExit = ::finish) }
    }
}
