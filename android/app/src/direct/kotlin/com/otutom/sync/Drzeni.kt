package com.otutom.sync

import android.app.ActivityManager
import android.app.AlarmManager
import android.app.ApplicationExitInfo
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Environment
import android.os.PowerManager
import android.os.SystemClock
import android.util.Log
import org.json.JSONObject
import rikka.shizuku.Shizuku
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.concurrent.thread

/**
 * Hlídání běhu přes Shizuku. Zapíná ho uživatel; bez Shizuku aplikace běží jako dřív.
 * Nejdřív se zjistí stav a nastaví se jen to, co chybí. Počítá se, kolikrát to telefon zrušil.
 */
object Drzeni {
    private const val BALICEK = "moe.shizuku.privileged.api"
    private const val ZADOST = 4711
    private const val OBNOVA = 6 * 3600_000L
    private const val BUDIK = 30 * 60_000L
    private val bezi = AtomicBoolean()
    private val posloucha = AtomicBoolean()

    private fun pamet(c: Context) = c.getSharedPreferences("shizuku", Context.MODE_PRIVATE)

    fun zapnuto(c: Context) = pamet(c).getBoolean("zapnuto", false)

    /** chybi | stoji | zeptat | ok */
    fun stav(c: Context): String {
        try {
            if (Shizuku.pingBinder())
                return if (!Shizuku.isPreV11() && Shizuku.checkSelfPermission() == PackageManager.PERMISSION_GRANTED) "ok" else "zeptat"
        } catch (e: Throwable) {
            Log.w("SyncOtuTom", "Shizuku", e)
        }
        return if (runCatching { c.packageManager.getPackageInfo(BALICEK, 0) }.isSuccess) "stoji" else "chybi"
    }

    fun prehled(c: Context): JSONObject {
        val p = pamet(c)
        return JSONObject().put("stav", stav(c)).put("zapnuto", zapnuto(c)).put("zruseno", p.getInt("zruseno", 0))
            .put("polozky", JSONObject(p.getString("polozky", "{}")!!))
    }

    fun otevri(c: Context) {
        c.packageManager.getLaunchIntentForPackage(BALICEK)?.let { c.startActivity(it) }
    }

    /** Přepínač v Nastavení. Vypnutí jen přestane hlídat, nastavení telefonu nechá. */
    fun prepni(c: Context, zap: Boolean, hotovo: () -> Unit) {
        if (!zap || stav(c) == "ok") {
            pamet(c).edit().putBoolean("zapnuto", zap).apply()
            budik(c)
            if (zap) obnov(c, true, hotovo) else hotovo()
            return
        }
        if (stav(c) != "zeptat") return hotovo()
        val l = object : Shizuku.OnRequestPermissionResultListener {
            override fun onRequestPermissionResult(kod: Int, vysledek: Int) {
                if (kod != ZADOST) return
                Shizuku.removeRequestPermissionResultListener(this)
                if (vysledek == PackageManager.PERMISSION_GRANTED) prepni(c, true, hotovo) else hotovo()
            }
        }
        Shizuku.addRequestPermissionResultListener(l)
        try {
            Shizuku.requestPermission(ZADOST)
        } catch (e: Throwable) {
            Shizuku.removeRequestPermissionResultListener(l)
            zapis(c, "žádost o přístup: $e")
            hotovo()
        }
    }

    /** Start služby: hned, jak se Shizuku ozve. */
    fun start(c: Context) {
        budik(c)
        if (posloucha.compareAndSet(false, true)) runCatching { Shizuku.addBinderReceivedListenerSticky { obnov(c, false) {} } } else obnov(c, false) {}
    }

    private class Polozka(val klic: String, val prikaz: String, val plati: () -> Boolean)

    private fun polozky(c: Context): List<Polozka> {
        val p = c.packageName
        fun op(nazev: String) = spust("cmd appops get $p $nazev").second.lowercase()
        return buildList {
            add(Polozka("baterie", "cmd deviceidle whitelist +$p") { c.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(p) })
            add(Polozka("pozadi", "cmd appops set $p RUN_ANY_IN_BACKGROUND allow && cmd appops set $p RUN_IN_BACKGROUND allow") {
                listOf("RUN_ANY_IN_BACKGROUND", "RUN_IN_BACKGROUND").none { n -> op(n).let { "ignore" in it || "deny" in it } }
            })
            add(Polozka("opravneni", "cmd appops set $p AUTO_REVOKE_PERMISSIONS_IF_UNUSED ignore") { c.packageManager.isAutoRevokeWhitelisted })
            if (Build.MANUFACTURER.lowercase() in listOf("xiaomi", "redmi", "poco")) // automatické spouštění v HyperOS
                add(Polozka("start", "cmd appops set $p 10008 allow") { "allow" in op("10008") })
        }
    }

    fun obnov(c: Context, hned: Boolean, hotovo: () -> Unit) {
        val p = pamet(c)
        if (!zapnuto(c) || stav(c) != "ok" || !hned && System.currentTimeMillis() - p.getLong("kdy", 0) < OBNOVA || !bezi.compareAndSet(false, true)) return hotovo()
        thread(name = "shizuku") {
            try {
                val minule = JSONObject(p.getString("polozky", "{}")!!)
                val ted = JSONObject()
                var zruseno = p.getInt("zruseno", 0)
                for (x in polozky(c)) {
                    var ok = runCatching { x.plati() }.getOrDefault(false)
                    if (!ok) {
                        if (minule.optBoolean(x.klic)) zruseno++
                        val v = runCatching { spust(x.prikaz) }.getOrElse { -1 to it.toString() }
                        ok = runCatching { x.plati() }.getOrDefault(false)
                        zapis(c, "${x.klic}: ${if (ok) "nastaveno" else "nejde nastavit"}${if (minule.optBoolean(x.klic)) ", telefon to mezitím zrušil" else ""} (kód ${v.first}) ${v.second.take(200)}")
                    }
                    ted.put(x.klic, ok)
                }
                p.edit().putString("polozky", ted.toString()).putInt("zruseno", zruseno).putLong("kdy", System.currentTimeMillis()).apply()
            } catch (e: Throwable) {
                zapis(c, e.toString())
            } finally {
                bezi.set(false)
                hotovo()
            }
        }
    }

    private fun spust(prikaz: String): Pair<Int, String> {
        // newProcess je v knihovně 13 soukromá, jiná cesta k příkazu bez vlastní služby není.
        val m = Shizuku::class.java.getDeclaredMethod("newProcess", Array<String>::class.java, Array<String>::class.java, String::class.java).apply { isAccessible = true }
        val p = m.invoke(null, arrayOf("sh", "-c", "($prikaz) 2>&1"), null, null) as Process
        var text = ""
        val cteni = thread { text = runCatching { p.inputStream.bufferedReader().readText() }.getOrDefault("") }
        // waitFor s časem u vzdáleného procesu hází „process hasn't exited“, proto se čeká ve vlákně.
        var kod = -1
        val cekani = thread { kod = runCatching { p.waitFor() }.getOrDefault(-1) }
        cekani.join(15_000)
        if (cekani.isAlive) runCatching { p.destroy() }
        cteni.join(2000)
        return kod to text.trim()
    }

    private fun zapis(c: Context, text: String) = SyncService.zapis("Shizuku: $text")

    // ---- budík: službu, kterou ukončil systém, znovu spustí ----

    fun budik(c: Context) {
        val a = c.getSystemService(AlarmManager::class.java)
        val i = PendingIntent.getBroadcast(c, 2, Intent(c, HlidacReceiver::class.java), PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        if (zapnuto(c)) a.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, SystemClock.elapsedRealtime() + BUDIK, i) else a.cancel(i)
    }

    /** Co ukončil uživatel, to se samo nespouští. */
    fun ukoncilUzivatel(c: Context) = runCatching {
        c.getSystemService(ActivityManager::class.java).getHistoricalProcessExitReasons(null, 0, 1).firstOrNull()?.reason == ApplicationExitInfo.REASON_USER_REQUESTED
    }.getOrDefault(false)
}

class HlidacReceiver : BroadcastReceiver() {
    override fun onReceive(c: Context, i: Intent) {
        Drzeni.budik(c)
        if (!Drzeni.zapnuto(c)) return
        if (SyncService.adresa != null) return Drzeni.obnov(c.applicationContext, false) {}
        if (Environment.isExternalStorageManager() && !Drzeni.ukoncilUzivatel(c))
            runCatching { SyncService.spust(c) }.onFailure { Log.w("SyncOtuTom", "obnovení služby", it) }
    }
}
