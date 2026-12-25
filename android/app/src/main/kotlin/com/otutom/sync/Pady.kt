package com.otutom.sync

import android.app.ActivityManager
import android.app.ApplicationExitInfo
import android.app.NotificationManager
import android.content.Context
import android.os.PowerManager
import android.os.Process
import android.system.OsConstants
import org.json.JSONArray
import org.json.JSONObject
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
            uloz(c, vse)
        }
    }

    // ---- vlastní historie: systém si pamatuje jen pár posledních ukončení ----

    private const val DEN = 24 * 3600_000L
    private const val NEJVYS = 50

    /** Jen závady; co ukončil uživatel, aktualizace nebo změna oprávnění, se nepočítá. */
    private fun zavada(i: ApplicationExitInfo) = when (i.reason) {
        ApplicationExitInfo.REASON_CRASH, ApplicationExitInfo.REASON_CRASH_NATIVE, ApplicationExitInfo.REASON_INITIALIZATION_FAILURE -> "pad"
        ApplicationExitInfo.REASON_ANR -> "nereaguje"
        ApplicationExitInfo.REASON_LOW_MEMORY -> "pamet"
        ApplicationExitInfo.REASON_EXCESSIVE_RESOURCE_USAGE -> "spotreba"
        // Zakázané volání jádra (SIGSYS) a podobné je chyba aplikace; SIGKILL poslal systém nebo výrobce telefonu.
        ApplicationExitInfo.REASON_SIGNALED -> if (i.status != OsConstants.SIGKILL) "pad"
            else if (ActivityManager.isLowMemoryKillReportSupported()) "system" else "pamet"
        ApplicationExitInfo.REASON_OTHER, REASON_FREEZER -> "system"
        else -> null
    }

    private fun historie(c: Context) = JSONArray(c.getSharedPreferences("pady", Context.MODE_PRIVATE).getString("historie", "[]"))

    private fun uloz(c: Context, nove: List<ApplicationExitInfo>) {
        val ted = System.currentTimeMillis()
        val h = historie(c)
        val out = (0 until h.length()).map { h.getJSONObject(it) }.toMutableList()
        for (i in nove.sortedBy { it.timestamp }) zavada(i)?.let {
            out += JSONObject().put("konec", i.timestamp).put("start", ted).put("proc", it).put("skryte", skryte(c))
        }
        c.getSharedPreferences("pady", Context.MODE_PRIVATE).edit()
            .putString("historie", JSONArray(out.filter { it.getLong("konec") > ted - 30 * DEN }.takeLast(NEJVYS)).toString()).apply()
    }

    /** Uživatel skryl stálé oznámení: vypnul jeho kanál, nebo oznámení celé aplikace. */
    fun skryte(c: Context): Boolean {
        val m = c.getSystemService(NotificationManager::class.java)
        return !m.areNotificationsEnabled() || m.getNotificationChannel(SyncService.KANAL)?.importance == NotificationManager.IMPORTANCE_NONE
    }

    /** Pro Nastavení: je oznámení skryté, platí výjimka z úspory baterie a co se za posledních 7 dní stalo. */
    fun prehled(c: Context): String {
        val h = historie(c)
        val od = System.currentTimeMillis() - 7 * DEN
        val druhy = (0 until h.length()).map { h.getJSONObject(it) }.filter { it.getLong("konec") > od }.groupingBy { it.getString("proc") }.eachCount()
        return JSONObject().put("skryte", skryte(c))
            .put("baterie", c.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(c.packageName))
            .put("shizuku", Drzeni.prehled(c))
            .put("zavady", JSONObject(druhy)).toString()
    }

    private const val REASON_FREEZER = 14 // ApplicationExitInfo.REASON_FREEZER, až od Androidu 14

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
        REASON_FREEZER -> "ukončil systém při uspání"
        else -> "důvod $r"
    }
}
