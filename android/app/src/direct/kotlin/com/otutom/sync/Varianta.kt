package com.otutom.sync

import android.app.Activity
import android.content.Intent
import android.net.Uri
import android.provider.Settings
import kotlin.concurrent.thread

/** Verze z webu a GitHubu. Druhá podoba je v src/play. */
object Varianta {
    const val OBCHOD = false

    /** Nainstaluje staženou novou verzi; false = uživatel to téhle aplikaci musí napřed povolit. */
    fun instaluj(a: Activity, hlas: (String) -> Unit): Boolean {
        if (!a.packageManager.canRequestPackageInstalls()) {
            a.runOnUiThread { a.startActivity(Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:${a.packageName}"))) }
            return false
        }
        thread { runCatching { Instalace.spust(a.applicationContext, SyncService.instalacka(), hlas) }.onFailure { hlas(it.message ?: "$it") } }
        return true
    }
}
