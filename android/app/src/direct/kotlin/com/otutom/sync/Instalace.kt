package com.otutom.sync

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageInstaller
import android.os.Build
import java.io.File

/** Instalace stažené nové verze. Podpis a otisk ověřilo jádro, instalaci potvrzuje uživatel v okně systému. */
object Instalace {
    private const val VYSLEDEK = "com.otutom.sync.INSTALACE"
    private var prijimac: BroadcastReceiver? = null

    /** Volat mimo hlavní vlákno; chybu hlásí funkce [chyba]. */
    @Synchronized
    fun spust(c: Context, cesta: String, chyba: (String) -> Unit) {
        val p = c.packageManager.packageInstaller
        p.mySessions.forEach { runCatching { p.abandonSession(it.sessionId) } } // nedokončené z minula
        prijimac?.let { runCatching { c.unregisterReceiver(it) } }
        val r = object : BroadcastReceiver() {
            override fun onReceive(x: Context, i: Intent) {
                when (val stav = i.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE)) {
                    PackageInstaller.STATUS_PENDING_USER_ACTION -> {
                        @Suppress("DEPRECATION") val okno: Intent? = i.getParcelableExtra(Intent.EXTRA_INTENT)
                        if (okno != null) runCatching { c.startActivity(okno.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }.onFailure { chyba(it.message ?: "$it") }
                    }
                    PackageInstaller.STATUS_SUCCESS, PackageInstaller.STATUS_FAILURE_ABORTED -> {} // zrušil ji uživatel
                    else -> {
                        val proc = i.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE) ?: "$stav"
                        SyncService.zapis("nová verze: instalace se nepovedla: $proc")
                        chyba(proc)
                    }
                }
            }
        }
        val filtr = IntentFilter(VYSLEDEK)
        if (Build.VERSION.SDK_INT >= 33) c.registerReceiver(r, filtr, Context.RECEIVER_NOT_EXPORTED)
        else @Suppress("UnspecifiedRegisterReceiverFlag") c.registerReceiver(r, filtr)
        prijimac = r
        val soubor = File(cesta)
        val par = PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL).apply {
            setAppPackageName(c.packageName)
            setSize(soubor.length())
        }
        val id = p.createSession(par)
        p.openSession(id).use { s ->
            s.openWrite("sync", 0, soubor.length()).use { ven ->
                soubor.inputStream().use { it.copyTo(ven) }
                s.fsync(ven)
            }
            // Výsledek doplňuje systém, proto měnitelný; adresát je jen tahle aplikace.
            val vlajky = PendingIntent.FLAG_UPDATE_CURRENT or (if (Build.VERSION.SDK_INT >= 31) PendingIntent.FLAG_MUTABLE else 0)
            s.commit(PendingIntent.getBroadcast(c, id, Intent(VYSLEDEK).setPackage(c.packageName), vlajky).intentSender)
        }
    }
}
