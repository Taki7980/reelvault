package com.reelvault.app.ui

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.sp

/**
 * Refined OLED Graphite tokens inspired by Linear, Immich, and Frame.io.
 * Deep charcoal avoids OLED scroll smear while keeping archived media vibrant.
 */
object VaultTokens {
    val Void = Color(0xFF06070A)
    val Surface = Color(0xFF101218)
    val Elevated = Color(0xFF171A22)
    val Hairline = Color(0xFF262A36)
    val HairlineSubtle = Color.White.copy(alpha = 0.08f)

    val InkPrimary = Color(0xFFF4F4F6)
    val InkSecondary = Color(0xFFA1A7B5)
    val InkTertiary = Color(0xFF5A6072)

    val Accent = Color(0xFF6366F1)
    val AccentSoft = Color(0xFF818CF8)
    val Ok = Color(0xFF30D158)
    val Warn = Color(0xFFFF9F0A)
    val Error = Color(0xFFFF453A)

    val MonoTabular = TextStyle(
        fontFamily = FontFamily.Monospace,
        fontFeatureSettings = "tnum",
        fontWeight = FontWeight.Medium,
        fontSize = 11.5.sp,
        letterSpacing = 0.2.sp,
        color = InkSecondary
    )
}

private val VaultColorScheme = darkColorScheme(
    primary = VaultTokens.Accent,
    onPrimary = Color.White,
    background = VaultTokens.Void,
    onBackground = VaultTokens.InkPrimary,
    surface = VaultTokens.Surface,
    onSurface = VaultTokens.InkPrimary,
    surfaceVariant = VaultTokens.Elevated,
    onSurfaceVariant = VaultTokens.InkSecondary,
    outline = VaultTokens.Hairline,
    error = VaultTokens.Error,
    onError = Color.White
)

@Composable
fun ReelVaultTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = VaultColorScheme,
        content = content
    )
}
