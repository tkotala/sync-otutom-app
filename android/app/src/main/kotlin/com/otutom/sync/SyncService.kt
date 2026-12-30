package com.otutom.sync

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.net.wifi.WifiManager
import android.os.BatteryManager
import android.os.Build
import android.os.Environment
import android.os.Handler
import android.os.HandlerThread
import android.os.IBinder
import android.os.PowerManager
import android.provider.Settings
import android.util.Log
import java.io.File

class SyncService : Service() {
    private lateinit var vlakno: HandlerThread
    private lateinit var h: Handler
    private lateinit var sit: Sit
    private var app: mobile.App? = null
    private var radio: Radio? = null
    private var multicast: WifiManager.MulticastLock? = null
    private var bdeni: PowerManager.WakeLock? = null
    private var posledni = ""

    private val probuzeni = object : BroadcastReceiver() {
        override fun onReceive(c: Context, i: Intent) = when (i.action) {
            Intent.ACTION_POWER_CONNECTED, Intent.ACTION_POWER_DISCONNECTED -> h.post { napajeni() }.let { }
            else -> zmena()
        }
    }
    private val oznamZmenu = Runnable { app?.networkChanged() }
    private val tep = object : Runnable {
        override fun run() {
            val a = app ?: return
            if (a.again()) return znovu()
            runCatching {
                if (a.active()) bdeni?.acquire(15_000)
                val t = a.status(java.util.Locale.getDefault().language)
                if (t != posledni) {
                    posledni = t
                    getSystemService(NotificationManager::class.java).notify(1, oznameni(t))
                }
            }
            runCatching { radio?.krok() }.onFailure { a.log("Bluetooth: $it") }
            h.postDelayed(this, 3000)
        }
    }

    override fun onBind(i: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        Pady.hlidej(this)
        getSystemService(NotificationManager::class.java)
            .createNotificationChannel(NotificationChannel(KANAL, getString(R.string.kanal), NotificationManager.IMPORTANCE_LOW))
        startForeground(1, oznameni(getString(R.string.spoustim)), ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE)
        vlakno = HandlerThread("sync").apply { start() }
        h = Handler(vlakno.looper)
        sit = Sit(this) { zmena() }
        multicast = getSystemService(WifiManager::class.java).createMulticastLock("sync-otutom").apply { setReferenceCounted(false); acquire() }
        bdeni = getSystemService(PowerManager::class.java).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "sync-otutom:prenos").apply { setReferenceCounted(false) }
        registerReceiver(probuzeni, IntentFilter().apply {
            addAction(Intent.ACTION_USER_PRESENT)
            addAction(Intent.ACTION_POWER_CONNECTED)
            addAction(Intent.ACTION_POWER_DISCONNECTED)
            addAction(PowerManager.ACTION_DEVICE_IDLE_MODE_CHANGED)
            addAction("android.net.wifi.WIFI_AP_STATE_CHANGED") // zapnutí a vypnutí vlastního hotspotu
        }, RECEIVER_EXPORTED)
        sit.start()
        h.post { jadro() }
    }

    private fun jadro() {
        try {
            val zaklad = File(Environment.getExternalStorageDirectory(), "Sync OtuTom").path
            val nazev = Settings.Global.getString(contentResolver, Settings.Global.DEVICE_NAME) ?: Build.MODEL
            val verze = packageManager.getPackageInfo(packageName, 0).versionName ?: ""
            app = mobile.Mobile.start(filesDir.path, zaklad, nazev, verze, java.util.TimeZone.getDefault().id, Varianta.OBCHOD, sit)
            napajeni()
            adresa = app!!.address()
            app!!.log("Android ${Build.VERSION.RELEASE}, ${Build.MANUFACTURER} ${Build.MODEL}")
            Pady.zapis(this) { app!!.log(it) }
            log = app
            Drzeni.start(applicationContext)
            if (Build.VERSION.SDK_INT >= 31 && Radio.umi(this)) radio = Radio(this, app!!)
            tep.run()
        } catch (e: Exception) {
            Log.e("SyncOtuTom", "start", e)
            chyba = e.message ?: e.toString()
            stopSelf()
        }
    }

    /** Obnova nastavení ze zálohy se provede při startu jádra; stránku si MainActivity načte z nové adresy. */
    private fun znovu() {
        adresa = null
        log = null
        if (Build.VERSION.SDK_INT >= 31) radio?.stop()
        radio = null
        app?.stop()
        app = null
        posledni = ""
        jadro()
    }

    /** Připojená nabíječka, i když je baterie plná nebo se nabíjení šetří. */
    private fun napajeni() {
        val b = registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED))
        app?.power((b?.getIntExtra(BatteryManager.EXTRA_PLUGGED, 0) ?: 0) != 0)
    }

    private fun zmena() { // víc hlášení naráz sloučit
        h.removeCallbacks(oznamZmenu)
        h.postDelayed(oznamZmenu, 300)
    }

    override fun onStartCommand(i: Intent?, f: Int, id: Int) = START_STICKY

    override fun onDestroy() {
        unregisterReceiver(probuzeni)
        sit.stop()
        adresa = null
        log = null
        h.removeCallbacksAndMessages(null)
        h.post { if (Build.VERSION.SDK_INT >= 31) radio?.stop(); radio = null; app?.stop(); app = null; vlakno.quitSafely() }
        multicast?.release()
        bdeni?.let { if (it.isHeld) it.release() }
        super.onDestroy()
    }

    private fun oznameni(text: String): Notification = Notification.Builder(this, KANAL)
        .setSmallIcon(R.drawable.stav).setContentTitle(getString(R.string.app)).setContentText(text)
        .setOngoing(true).setOnlyAlertOnce(true)
        .setContentIntent(PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE))
        .build()

    companion object {
        const val KANAL = "beh" // nepřejmenovávat: uživatel si ho může skrýt, nový by byl zase vidět
        @Volatile var adresa: String? = null
        @Volatile var chyba: String? = null
        @Volatile private var log: mobile.App? = null

        /** Cesta k ověřené instalačce nové verze, jinak výjimka s důvodem. */
        fun instalacka(): String = (log ?: throw IllegalStateException("aplikace teprve startuje")).installer()

        fun zapis(text: String) { runCatching { log?.log(text) } }

        fun spust(c: Context) {
            if (adresa == null) chyba = null
            c.startForegroundService(Intent(c, SyncService::class.java))
        }
    }
}

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(c: Context, i: Intent) {
        // Až po dokončení úvodu, tedy s povoleným přístupem k souborům.
        if (Environment.isExternalStorageManager()) runCatching { SyncService.spust(c) }.onFailure { Log.w("SyncOtuTom", "start po zapnutí", it) }
    }
}
