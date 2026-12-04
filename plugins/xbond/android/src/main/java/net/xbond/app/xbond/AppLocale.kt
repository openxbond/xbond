package net.xbond.app.xbond

import android.content.Context
import android.content.res.Configuration
import java.util.Locale

internal object AppLocale {
    private const val PREFS_NAME = "xbond_ui_preferences"
    private const val KEY_APP_LANG = "app_lang"

    fun savedCode(context: Context): String? = runCatching {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_APP_LANG, null)
    }.getOrNull()

    fun resolveLocale(code: String?): Locale? = when (code) {
        "zh_HK" -> Locale.Builder().setLanguage("zh").setRegion("HK").build()
        "zh_CN" -> Locale.Builder().setLanguage("zh").setRegion("CN").build()
        "en_US" -> Locale.Builder().setLanguage("en").setRegion("US").build()
        "ko" -> Locale.Builder().setLanguage("ko").build()
        "fa" -> Locale.Builder().setLanguage("fa").build()
        "ru" -> Locale.Builder().setLanguage("ru").build()
        else -> null
    }

    fun localizedContext(context: Context): Context {
        val locale = resolveLocale(savedCode(context)) ?: return context
        val config = Configuration(context.resources.configuration)
        config.setLocale(locale)
        return context.createConfigurationContext(config)
    }
}
