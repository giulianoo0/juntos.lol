package lol.juntos.tv.ui

import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.Composable
import androidx.compose.runtime.State
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.PointMode
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.lerp
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import lol.juntos.design.LocalMotionEnabled
import kotlin.math.PI
import kotlin.math.cos

private val TINTS = listOf(Color(0xFFFF7640), Color(0xFFF5B83D), Color(0xFF4FC38A), Color(0xFF4F8FF7), Color(0xFFB07CF2))

/** The tint keyframes (0, 20, 40, 60, 80 %), [shift] stops along for the ring's own order. */
private fun tint(phase: Float, shift: Int = 0): Color {
    val scaled = (((phase % 1f) + 1f) % 1f) * TINTS.size
    val i = scaled.toInt() % TINTS.size
    return lerp(TINTS[(i + shift) % TINTS.size], TINTS[(i + 1 + shift) % TINTS.size], scaled - scaled.toInt())
}

/** ease-in-out between the two ends, there and back. */
private fun swing(phase: Float): Float {
    val t = ((phase % 1f) + 1f) % 1f
    val back = if (t < 0.5f) t * 2 else 2 - t * 2
    return (0.5f - cos(back * PI.toFloat()) / 2)
}

private class Shape(
    val left: Float?, val top: Float?, val right: Float?, val bottom: Float?,
    val leftFraction: Float? = null, val topFraction: Float? = null, val rightFraction: Float? = null,
    val width: Float, val height: Float, val corner: Float, val turn: Float, val turnTo: Float,
    val dx: Float, val dy: Float, val tintDelay: Float, val floatDelay: Float,
    val ring: Float = 0f, val alpha: Float = 0.1f,
)

// TvBackdrop.module.css, in rem: where each shape sits, how it drifts and when its colors start.
private val SHAPES = listOf(
    Shape(left = -6f, top = -8f, right = null, bottom = null, width = 30f, height = 30f, corner = 15f, turn = 0f, turnTo = 0f, dx = 2.5f, dy = 1.5f, tintDelay = 0f, floatDelay = 4f),
    Shape(left = null, top = null, right = -5f, bottom = -7f, width = 26f, height = 26f, corner = 5f, turn = 18f, turnTo = 26f, dx = -2f, dy = -1.5f, tintDelay = 9f, floatDelay = 12f),
    Shape(left = null, top = 7f, right = null, bottom = null, rightFraction = 0.18f, width = 22f, height = 9f, corner = 4.5f, turn = -24f, turnTo = -16f, dx = -1.5f, dy = 2f, tintDelay = 18f, floatDelay = 6f),
    Shape(left = null, top = null, right = null, bottom = 9f, leftFraction = 0.22f, width = 14f, height = 14f, corner = 7f, turn = 0f, turnTo = 0f, dx = 2.5f, dy = 1.5f, tintDelay = 27f, floatDelay = 18f, ring = 2.25f),
    Shape(left = null, top = null, right = null, bottom = null, leftFraction = 0.54f, topFraction = 0.42f, width = 6f, height = 6f, corner = 3f, turn = 0f, turnTo = 0f, dx = 2.5f, dy = 1.5f, tintDelay = 13f, floatDelay = 22f, alpha = 0.14f),
)

private const val TINT_S = 36f
private const val FLOAT_S = 28f

/**
 * The TV's ground: a faint grid of dots and a few big shapes that drift and slowly pass from one
 * color to the next. Only the layers' transforms and their fill move, so old boxes keep up.
 */
@Composable
fun Backdrop(modifier: Modifier = Modifier) {
    val moving = LocalMotionEnabled.current
    val clock: State<Float> = if (moving) {
        rememberInfiniteTransition(label = "backdrop").animateFloat(
            0f, TINT_S * FLOAT_S,
            infiniteRepeatable(tween((TINT_S * FLOAT_S * 1000).toInt(), easing = LinearEasing), RepeatMode.Restart),
            label = "seconds",
        )
    } else {
        remember { mutableFloatStateOf(0f) }
    }
    BoxWithConstraints(modifier.fillMaxSize().background(TvColors.ground)) {
        val w = maxWidth
        val h = maxHeight
        for (shape in SHAPES) {
            val x: Dp = when {
                shape.left != null -> shape.left.rem
                shape.leftFraction != null -> w * shape.leftFraction
                shape.right != null -> w - shape.right.rem - shape.width.rem
                else -> w - w * shape.rightFraction!! - shape.width.rem
            }
            val y: Dp = when {
                shape.top != null -> shape.top.rem
                shape.topFraction != null -> h * shape.topFraction
                else -> h - shape.bottom!!.rem - shape.height.rem
            }
            Box(
                Modifier
                    .offset(x, y)
                    .size(shape.width.rem, shape.height.rem)
                    .graphicsLayer {
                        val drift = swing((clock.value + shape.floatDelay) / FLOAT_S)
                        translationX = shape.dx.rem.toPx() * drift
                        translationY = shape.dy.rem.toPx() * drift
                        rotationZ = shape.turn + (shape.turnTo - shape.turn) * drift
                        alpha = shape.alpha
                    }
                    .drawBehind {
                        val ring = shape.ring > 0f
                        val color = if (moving) tint((clock.value + shape.tintDelay) / TINT_S, if (ring) 3 else 0) else if (ring) TINTS[0] else TINTS[3]
                        val corner = CornerRadius(shape.corner.rem.toPx())
                        if (ring) {
                            val stroke = shape.ring.rem.toPx()
                            drawCircle(color, radius = size.minDimension / 2 - stroke / 2, style = Stroke(stroke))
                        } else {
                            drawRoundRect(color, cornerRadius = corner)
                        }
                    },
            )
        }
        Texture()
    }
}

/** A fine grid of dots over everything, in grey only; drawn once, since nothing in it moves. */
@Composable
private fun Texture() {
    Canvas(Modifier.fillMaxSize()) {
        val step = 1.5.rem.toPx()
        val area = size
        val points = buildList {
            var y = step / 2
            while (y < area.height) {
                var x = step / 2
                while (x < area.width) {
                    add(Offset(x, y))
                    x += step
                }
                y += step
            }
        }
        drawPoints(points, PointMode.Points, Color.White.copy(alpha = 0.07f), strokeWidth = 2.dp.toPx(), cap = StrokeCap.Round)
    }
}
