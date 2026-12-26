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
 * True OLED Graphite design tokens aligned with ReelVault's desktop TUI theme.
 * Neutral canvas keeps archived photos and reels vibrant with zero hue fighting.
 */
object VaultTokens {
    val Void = Color(0xFF000000)
    val Surface = Color(0xFF0E0E10)
    val Elevated = Color(0xFF18181B)
    val Hairline = Color(0xFF27272A)

    val InkPrimary = Color(0xFFF4F4F5)
    val InkSecondary = Color(0xFFA1A1AA)
    val InkTertiary = Color(0xFF52525B)

    val Accent = Color(0xFF0A84FF)
    val Ok = Color(0xFF30D158)
    val Warn = Color(0xFFFF9F0A)
    val Error = Color(0xFFFF453A)

    val MonoTabular = TextStyle(
        fontFamily = FontFamily.Monospace,
        fontFeatureSettings = "tnum",
        fontWeight = FontWeight.Medium,
        fontSize = 12.sp,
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
