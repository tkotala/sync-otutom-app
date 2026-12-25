package com.otutom.sync

import android.app.ActivityManager
import android.app.ApplicationExitInfo
import android.content.Context
import android.os.Process
import java.io.File
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/** Pády a ukončení aplikace do vlastního logu, ať jde příčinu dohledat. Nic neodesílá. */
object Pady {
    private var hlida = false

    /** Výpis pádu se uloží hned, do logu se dostane při dalším startu. */
    fun hlidej(c: Context) {
        if (hlida) return
        hlida = true
        val soubor = soubor(c)
        val puvodni = Thread.getDefaultUncaughtExceptionHandler()
        Thread.setDefaultUncaughtExceptionHandler { t, e ->
            runCatching { soubor.writeText(e.stackTraceToString().take(6000)) }
            puvodni?.uncaughtException(t, e) ?: Process.killProcess(Process.myPid())
        }
    }

    private fun soubor(c: Context) = File(c.filesDir, "pad.txt")

    fun zapis(c: Context, log: (String) -> Unit) {
        val f = soubor(c)
        runCatching {
            if (f.exists()) {
                log("aplikace minule spadla:\n" + f.readText())
                f.delete()
            }
        }
        runCatching {
            val p = c.getSharedPreferences("pady", Context.MODE_PRIVATE)
            val od = p.getLong("do", 0)
            val vse = c.getSystemService(ActivityManager::class.java).getHistoricalProcessExitReasons(null, 0, 10).filter { it.timestamp > od }
            for (i in vse.reversed()) {
                val kdy = SimpleDateFormat("yyyy-MM-dd HH:mm:ss", Locale.ROOT).format(Date(i.timestamp))
                log("minulý běh skončil $kdy: ${duvod(i.reason)}, kód ${i.status}, důležitost ${i.importance}, paměť ${i.pss / 1024} MB${i.description?.let { ", $it" } ?: ""}")
            }
            vse.maxOfOrNull { it.timestamp }?.let { p.edit().putLong("do", it).apply() }
        }
    }

    private fun duvod(r: Int) = when (r) {
        ApplicationExitInfo.REASON_CRASH -> "pád aplikace"
        ApplicationExitInfo.REASON_CRASH_NATIVE -> "pád jádra"
        ApplicationExitInfo.REASON_ANR -> "neodpovídala"
        ApplicationExitInfo.REASON_LOW_MEMORY -> "málo paměti"
        ApplicationExitInfo.REASON_EXCESSIVE_RESOURCE_USAGE -> "příliš velká spotřeba"
        ApplicationExitInfo.REASON_USER_REQUESTED -> "ukončil uživatel nebo aktualizace"
        ApplicationExitInfo.REASON_USER_STOPPED -> "zastaven profil uživatele"
        ApplicationExitInfo.REASON_PERMISSION_CHANGE -> "změna oprávnění"
        ApplicationExitInfo.REASON_SIGNALED -> "ukončil systém"
        ApplicationExitInfo.REASON_EXIT_SELF -> "skončila sama"
        ApplicationExitInfo.REASON_INITIALIZATION_FAILURE -> "nepodařil se start"
        ApplicationExitInfo.REASON_DEPENDENCY_DIED -> "skončila závislost"
        else -> "důvod $r"
    }
}
