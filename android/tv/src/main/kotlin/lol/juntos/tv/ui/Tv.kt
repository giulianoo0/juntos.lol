package lol.juntos.tv.ui

import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsFocusedAsState
import androidx.compose.foundation.layout.Box
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.em
import androidx.compose.ui.unit.sp
import lol.juntos.design.JuntosFonts
import lol.juntos.design.pop
import lol.juntos.design.settle

/*
 * The TV at ten feet (web/src/tv/tv.module.css). The page sets 1rem to a 45th of the screen's
 * height; a TV is 540 dp tall at any resolution, so 1rem is 12 dp here and the sizes carry over.
 */
val Number.rem: Dp get() = (toFloat() * 12).dp
val Number.remSp: TextUnit get() = (toFloat() * 12).sp

object TvColors {
    val ground = Color(0xFF0E0E10)
    val splash = Color(0xFF0C0A0B)
    val text = Color(0xFFF4F2F1)
    val muted = Color(0xFFF4F2F1).copy(alpha = 0.72f)
    val faint = Color.White.copy(alpha = 0.6f)
    val overlay = Color(0xFF1C1A1B)
    val card = Color(0xFF16161A).copy(alpha = 0.82f)
    val button = Color.White.copy(alpha = 0.08f)
    val brand = Color(0xFFFF7640)
    val primary = Color(0xFF5494EC)
    val danger = Color(0xFFEF4445)
    val live = Color(0xFF22C55E)
    val juntos = Color(0xFF23A55A)
    val idle = Color(0xFFF0B232)
    val dnd = Color(0xFFF23F43)
}

object TvType {
    val body = TextStyle(fontFamily = JuntosFonts.sans, color = TvColors.text, fontSize = 1.25.remSp, letterSpacing = (-0.005).em)
    val display = TextStyle(fontFamily = JuntosFonts.display, color = TvColors.text, fontWeight = FontWeight.Bold, letterSpacing = (-0.03).em, lineHeight = 1.05.em)
    val label = body.copy(fontSize = 1.125.remSp, fontWeight = FontWeight.Medium, color = TvColors.muted, letterSpacing = 0.08.em)
    val mono = TextStyle(fontFamily = JuntosFonts.mono, color = TvColors.text, fontWeight = FontWeight.Medium)
}

/**
 * Something the remote lands on: it lifts and turns white with the focus, as the system's own
 * buttons do, on the spring the site's popovers use. [content] hears whether it has the focus.
 */
@Composable
fun TvButton(
    onClick: () -> Unit,
    shape: Shape,
    modifier: Modifier = Modifier,
    idle: Color = TvColors.button,
    focused: Color = Color.White,
    lift: Float = 1.12f,
    interaction: MutableInteractionSource = remember { MutableInteractionSource() },
    content: @Composable (focused: Boolean) -> Unit,
) {
    val isFocused by interaction.collectIsFocusedAsState()
    val scale by animateFloatAsState(if (isFocused) lift else 1f, if (isFocused) pop() else settle(), label = "lift")
    Box(
        modifier
            .graphicsLayer { scaleX = scale; scaleY = scale }
            .shadow(if (isFocused) 16.dp else 0.dp, shape, clip = false)
            .clip(shape)
            .background(if (isFocused) focused else idle)
            .clickable(interaction, indication = null, onClick = onClick),
        contentAlignment = Alignment.Center,
    ) {
        content(isFocused)
    }
}
