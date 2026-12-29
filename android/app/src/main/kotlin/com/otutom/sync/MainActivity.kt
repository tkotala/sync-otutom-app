package com.otutom.sync

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.app.AlertDialog
import android.app.NotificationManager
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.os.PowerManager
import android.provider.Settings
import android.view.View
import android.view.WindowInsets
import android.view.WindowInsetsController
import android.webkit.JavascriptInterface
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import com.google.zxing.client.android.Intents
import com.google.zxing.integration.android.IntentIntegrator
import org.json.JSONObject

class MainActivity : Activity() {
    private val h = Handler(Looper.getMainLooper())
    private lateinit var obal: FrameLayout
    private var web: WebView? = null
    private var nactena: String? = null
    private var vyber: ValueCallback<Array<Uri>>? = null
    private var uvodHotov = false
    private var odkaz: String? = null // QR kód otevřený foťákem, čeká na načtení stránky
    private var stranka = false

    override fun onCreate(b: Bundle?) {
        super.onCreate(b)
        obal = FrameLayout(this)
        obal.setOnApplyWindowInsetsListener { v, i ->
            val s = i.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.ime() or WindowInsets.Type.displayCutout())
            v.setPadding(s.left, s.top, s.right, s.bottom)
            WindowInsets.CONSUMED
        }
        setContentView(obal)
        ikonyListy()
        if (Build.VERSION.SDK_INT >= 33) {
            onBackInvokedDispatcher.registerOnBackInvokedCallback(android.window.OnBackInvokedDispatcher.PRIORITY_DEFAULT) { zpet() }
        }
        if (b == null) {
            prijmiOdkaz(intent)
        }
    }

    /** Lišta má barvu stránky a na světlém pozadí tmavé ikony, i když se vzhled telefonu přepne za běhu. Dolní lišta je do Androidu 14 černá. */
    @Suppress("DEPRECATION")
    private fun ikonyListy() {
        window.setBackgroundDrawableResource(R.color.pozadi)
        window.statusBarColor = getColor(R.color.pozadi) // od Androidu 15 bez účinku, tam je vidět pozadí okna
        val tmavy = resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK == Configuration.UI_MODE_NIGHT_YES
        var co = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
        if (Build.VERSION.SDK_INT >= 35) co = co or WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS
        window.insetsController?.setSystemBarsAppearance(if (tmavy) 0 else co, co)
    }

    override fun onConfigurationChanged(c: Configuration) {
        super.onConfigurationChanged(c)
        ikonyListy()
    }

    override fun onNewIntent(i: Intent) {
        super.onNewIntent(i)
        prijmiOdkaz(i)
        zeptejSe()
    }

    // ---- QR kód z foťáku ----

    private fun prijmiOdkaz(i: Intent) {
        val t = i.takeIf { it.action == Intent.ACTION_VIEW && it.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY == 0 }?.dataString ?: return
        if (!t.startsWith("syncotutom:", true) || t.length > 8192) return
        odkaz = if (t.substringAfter(':').startsWith("%7B", true)) Uri.decode(t) else t
    }

    /** Odkaz může poslat i cizí stránka nebo aplikace, proto se bez potvrzení nikdy nepáruje. */
    private fun zeptejSe() {
        val t = odkaz ?: return
        if (!stranka || isFinishing) return
        odkaz = null
        val q = runCatching { JSONObject(t.substringAfter(':')) }.getOrNull()
        val predej = { web?.evaluateJavascript("onLink(${JSONObject.quote(t)})", null) }
        if (q == null) { predej(); return } // stránka ukáže, že to není náš kód
        val id = q.optString("id").take(8).chunked(4).joinToString("-")
        AlertDialog.Builder(this).setTitle(R.string.sparovat_nadpis)
            .setMessage(getString(R.string.sparovat_text, q.optString("n").take(60), id))
            .setPositiveButton(R.string.sparovat) { _, _ -> predej() }
            .setNegativeButton(R.string.zrusit, null).show()
    }

    override fun onResume() {
        super.onResume()
        uvodHotov = uvodHotov || getPreferences(MODE_PRIVATE).getBoolean("uvod", false)
        if (Environment.isExternalStorageManager() && uvodHotov) spust() else uvod()
        web?.evaluateJavascript("window.onBack&&onBack()", null) // návrat z nastavení telefonu
    }

    override fun onPause() {
        h.removeCallbacksAndMessages(null)
        super.onPause()
    }

    // ---- úvod s oprávněními ----

    private fun uvod() {
        val dp = resources.displayMetrics.density
        val l = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; val p = (20 * dp).toInt(); setPadding(p, p, p, p) }
        fun text(t: String, sp: Float = 16f) = l.addView(TextView(this).apply { text = t; textSize = sp; setPadding(0, (10 * dp).toInt(), 0, 0) })
        fun tlacitko(t: String, zap: Boolean = true, f: () -> Unit) = l.addView(Button(this).apply { text = t; textSize = 16f; isAllCaps = false; isEnabled = zap; setOnClickListener { f() } })
        fun krok(nazev: Int, proc: Int, ok: Boolean, f: () -> Unit) {
            text(getString(proc))
            tlacitko(getString(nazev) + if (ok) " – " + getString(R.string.povoleno) else "", !ok, f)
        }
        text(getString(R.string.app), 24f)
        text(getString(R.string.uvod))
        val soubory = Environment.isExternalStorageManager()
        krok(R.string.soubory, R.string.soubory_proc, soubory) {
            startActivity(Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, Uri.parse("package:$packageName")))
        }
        val ozn = Build.VERSION.SDK_INT < 33 || checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED
        krok(R.string.oznameni, R.string.oznameni_proc, ozn) { if (Build.VERSION.SDK_INT >= 33) requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 1) }
        val bat = getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(packageName)
        krok(R.string.baterie, R.string.baterie_proc, bat) { baterie() }
        if (!bat) text(getString(R.string.baterie_navod))
        tlacitko(getString(R.string.pokracovat), soubory) {
            getPreferences(MODE_PRIVATE).edit().putBoolean("uvod", true).apply()
            uvodHotov = true
            spust()
        }
        ukaz(ScrollView(this).apply { addView(l) })
    }

    override fun onRequestPermissionsResult(c: Int, p: Array<out String>, r: IntArray) {
        super.onRequestPermissionsResult(c, p, r)
        if (!uvodHotov) return uvod()
        if (c == BLUETOOTH && r.isNotEmpty() && r.any { it != PackageManager.PERMISSION_GRANTED } && p.none { shouldShowRequestPermissionRationale(it) })
            startActivity(Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:$packageName")))
    }

    /** Výjimku nastaví uživatel sám v seznamu telefonu, aplikace o ni přímo nežádá. */
    private fun baterie() = startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))

    private fun ukaz(v: View) { obal.removeAllViews(); obal.addView(v) }

    // ---- stránka ----

    private fun spust() {
        SyncService.spust(this)
        cekej()
    }

    private fun cekej() {
        val a = SyncService.adresa
        val e = SyncService.chyba
        when {
            a != null -> if (nactena != a) nacti(a)
            e != null -> ukaz(TextView(this).apply { text = getString(R.string.chyba, e); textSize = 16f; setPadding(40, 40, 40, 40); setTextIsSelectable(true) })
        }
        h.postDelayed({ cekej() }, if (a == null) 200 else 2000) // služba se může restartovat s novou adresou
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun nacti(a: String) {
        web?.destroy()
        val w = WebView(this)
        w.settings.javaScriptEnabled = true
        w.settings.domStorageEnabled = true
        w.settings.allowFileAccess = false
        stranka = false
        w.webViewClient = object : WebViewClient() {
            override fun onPageFinished(v: WebView, url: String) {
                if (v !== web) return
                stranka = true
                zeptejSe()
            }

            // Mimo vlastní stránku se nikam nechodí; most níže tak nikdo cizí nedostane.
            override fun shouldOverrideUrlLoading(v: WebView, r: WebResourceRequest): Boolean {
                if (a.startsWith(r.url.scheme + "://" + r.url.authority + "/")) return false
                if (r.url.scheme == "https" && r.url.host in ODKAZY) // aktuality a nové verze otevře prohlížeč nebo obchod
                    runCatching { startActivity(Intent(Intent.ACTION_VIEW, r.url)) }
                return true
            }
        }
        w.webChromeClient = object : WebChromeClient() {
            override fun onShowFileChooser(v: WebView, cb: ValueCallback<Array<Uri>>, p: FileChooserParams): Boolean {
                vyber?.onReceiveValue(null)
                vyber = cb
                startActivityForResult(p.createIntent(), VYBER)
                return true
            }
        }
        w.addJavascriptInterface(Most(), "SyncNative")
        w.loadUrl(a)
        web = w
        nactena = a
        ukaz(w)
    }

    private inner class Most {
        @JavascriptInterface
        fun scan() = runOnUiThread {
            IntentIntegrator(this@MainActivity).setDesiredBarcodeFormats(IntentIntegrator.QR_CODE)
                .setPrompt(getString(R.string.qr)).setBeepEnabled(false).setOrientationLocked(false).initiateScan()
        }

        @JavascriptInterface
        fun beh(): String = Pady.prehled(this@MainActivity)

        /** Skrýt stálé oznámení smí jen uživatel v nastavení telefonu, aplikace mu ho otevře. */
        @JavascriptInterface
        fun oznameni() = runOnUiThread {
            val vse = getSystemService(NotificationManager::class.java).areNotificationsEnabled()
            startActivity(Intent(if (vse) Settings.ACTION_CHANNEL_NOTIFICATION_SETTINGS else Settings.ACTION_APP_NOTIFICATION_SETTINGS)
                .putExtra(Settings.EXTRA_APP_PACKAGE, packageName).putExtra(Settings.EXTRA_CHANNEL_ID, SyncService.KANAL))
        }

        /** Nainstaluje staženou novou verzi; false = uživatel to téhle aplikaci musí napřed povolit. */
        @JavascriptInterface
        fun instaluj(): Boolean =
            Varianta.instaluj(this@MainActivity) { t -> runOnUiThread { web?.evaluateJavascript("msg(${JSONObject.quote(t)})", null) } }

        @JavascriptInterface
        fun baterie() = runOnUiThread { this@MainActivity.baterie() }

        /** Hlídání přes Shizuku; výsledek stránka uvidí po překreslení. */
        @JavascriptInterface
        fun shizuku(zap: Boolean) = runOnUiThread {
            Drzeni.prepni(applicationContext, zap) { runOnUiThread { web?.evaluateJavascript("drawSet()", null) } }
        }

        @JavascriptInterface
        fun shizukuOtevri() = runOnUiThread { Drzeni.otevri(this@MainActivity) }

        /** Povolit Bluetooth; po dvojím odmítnutí se systém už neptá, pak pomůže jen jeho nastavení. */
        @JavascriptInterface
        fun bluetooth() = runOnUiThread {
            if (Radio.umi(this@MainActivity) && !Radio.povoleno(this@MainActivity)) requestPermissions(Radio.PRAVA, BLUETOOTH)
        }
    }

    @Deprecated("Deprecated in Java")
    override fun onActivityResult(kod: Int, vysledek: Int, data: Intent?) {
        if (kod == VYBER) {
            vyber?.onReceiveValue(WebChromeClient.FileChooserParams.parseResult(vysledek, data))
            vyber = null
            return
        }
        val text = IntentIntegrator.parseActivityResult(kod, vysledek, data)?.contents
        if (text != null) web?.evaluateJavascript("onQR(${JSONObject.quote(text)})", null)
        else if (data?.getBooleanExtra(Intents.Scan.MISSING_CAMERA_PERMISSION, false) == true)
            web?.evaluateJavascript("msg(${JSONObject.quote(getString(R.string.qr_chyba))})", null)
    }

    private fun zpet() {
        val w = web
        if (w == null || w.parent == null) finish()
        else w.evaluateJavascript("window.goBack&&goBack()") { if (it != "true") moveTaskToBack(true) }
    }

    @SuppressLint("GestureBackNavigation")
    @Deprecated("Deprecated in Java")
    override fun onBackPressed() = zpet()

    override fun onDestroy() {
        web?.destroy()
        super.onDestroy()
    }

    private companion object {
        const val VYBER = 7
        const val BLUETOOTH = 8
        val ODKAZY = setOf("sync.otutom.com", "otutom.com", "github.com", "play.google.com") // jen to, na co stránka sama odkazuje
    }
}
