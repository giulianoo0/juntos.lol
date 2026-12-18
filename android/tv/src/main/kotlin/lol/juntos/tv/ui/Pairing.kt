package lol.juntos.tv.ui

import android.graphics.Bitmap
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.CubicBezierEasing
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.FilterQuality
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.dp
import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.qrcode.QRCodeWriter
import com.google.zxing.qrcode.decoder.ErrorCorrectionLevel
import lol.juntos.core.tv.PairStatus
import lol.juntos.core.tv.Pairing
import lol.juntos.core.tv.TvService
import lol.juntos.core.tv.linkUrl
import lol.juntos.core.tv.pairUntilLinked
import lol.juntos.design.LocalMotionEnabled
import lol.juntos.design.Wordmark

/** The QR the phone reads, one module per pixel: the image scales it up without smoothing. */
private fun qrBitmap(text: String): ImageBitmap {
    val matrix = QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, 0, 0, mapOf(EncodeHintType.MARGIN to 0, EncodeHintType.ERROR_CORRECTION to ErrorCorrectionLevel.M))
    val pixels = IntArray(matrix.width * matrix.height) { i -> if (matrix.get(i % matrix.width, i / matrix.width)) 0xFF000000.toInt() else 0xFFFFFFFF.toInt() }
    return Bitmap.createBitmap(pixels, matrix.width, matrix.height, Bitmap.Config.ARGB_8888).asImageBitmap()
}

/** Comes in rising and settling, as the page's tvRise, after [delayMs]. */
@Composable
fun Modifier.rise(delayMs: Int = 0, from: Float = 1.5f, scaleFrom: Float = 0.97f): Modifier {
    val moving = LocalMotionEnabled.current
    val progress = remember { Animatable(if (moving) 0f else 1f) }
    LaunchedEffect(Unit) { if (moving) progress.animateTo(1f, tween(700, delayMs, TvSpring)) }
    return graphicsLayer {
        val p = progress.value
        alpha = p.coerceIn(0f, 1f)
        translationY = from.rem.toPx() * (1 - p)
        val s = scaleFrom + (1 - scaleFrom) * p
        scaleX = s
        scaleY = s
    }
}

/** The page's cubic-bezier(0.34, 1.4, 0.64, 1): a pop that overshoots a little. */
val TvSpring = CubicBezierEasing(0.34f, 1.4f, 0.64f, 1f)

/** A code and its QR, until a phone links them to an account (PairingScreen.tsx). */
@Composable
fun PairingScreen(service: TvService, baseUrl: String, onLinked: (PairStatus.Linked) -> Unit) {
    var pairing by remember { mutableStateOf<Pairing?>(null) }
    LaunchedEffect(service) { onLinked(service.pairUntilLinked({ pairing = it })) }
    val host = remember(baseUrl) { java.net.URI(baseUrl).host ?: baseUrl }
    val code = pairing?.code.orEmpty()
    val qr = remember(code) { if (code.isEmpty()) null else qrBitmap(linkUrl(baseUrl, code)) }
    val ready by animateFloatAsState(if (qr != null) 1f else 0.35f, tween(320), label = "qr")

    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
        Backdrop()
        Column(horizontalAlignment = Alignment.CenterHorizontally) {
            Wordmark(ink = TvColors.text, arrow = TvColors.brand, modifier = Modifier.height(2.25.rem).rise())
            Text(
                "Vincular TV",
                style = TvType.display.copy(fontSize = 4.remSp),
                modifier = Modifier.padding(top = 2.5.rem, bottom = 2.75.rem).rise(80),
            )
            Row(
                Modifier
                    .rise(160, from = 0f, scaleFrom = 0.86f)
                    .shadow(24.dp, RoundedCornerShape(2.5.rem), clip = false, ambientColor = Color.Black, spotColor = Color.Black)
                    .background(TvColors.card, RoundedCornerShape(2.5.rem))
                    .padding(start = 2.5.rem, top = 2.5.rem, bottom = 2.5.rem, end = 3.5.rem),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Box(
                    Modifier.size(16.rem).alpha(ready).background(Color.White, RoundedCornerShape(1.75.rem)).padding(1.25.rem),
                ) {
                    if (qr != null) key(code) {
                        Image(qr, contentDescription = linkUrl(baseUrl, code), filterQuality = FilterQuality.None, modifier = Modifier.fillMaxSize().rise(0, from = 0f, scaleFrom = 0.86f))
                    }
                }
                Spacer(Modifier.width(3.5.rem))
                Column {
                    Text("NO CELULAR", style = TvType.label)
                    Spacer(Modifier.height(0.75.rem))
                    Text(
                        buildAnnotatedString {
                            withStyle(SpanStyle(color = TvColors.text, fontWeight = FontWeight.SemiBold)) { append(host) }
                            append("/tv/vincular")
                        },
                        style = TvType.mono.copy(fontSize = 2.remSp, color = TvColors.muted),
                    )
                    Box(Modifier.padding(vertical = 2.25.rem).width(28.rem).height(1.dp).background(Color.White.copy(alpha = 0.08f)))
                    Text("CÓDIGO", style = TvType.label)
                    Spacer(Modifier.height(0.75.rem))
                    Code(code)
                }
            }
        }
    }
}

@Composable
private fun Code(code: String) {
    Row(horizontalArrangement = Arrangement.spacedBy(0.25.rem)) {
        repeat(8) { index ->
            key(code, index) {
                if (index == 4) Spacer(Modifier.width(1.rem))
                Box(
                    Modifier.width(3.25.rem).height(5.25.rem).rise(index * 40, from = 0.75f, scaleFrom = 1f),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(code.getOrNull(index)?.toString().orEmpty(), style = TvType.mono.copy(fontSize = 3.5.remSp, fontWeight = FontWeight.SemiBold))
                }
            }
        }
    }
}
