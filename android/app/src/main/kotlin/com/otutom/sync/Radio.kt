package com.otutom.sync

import android.Manifest
import android.annotation.SuppressLint
import android.bluetooth.BluetoothAdapter
import android.bluetooth.BluetoothDevice
import android.bluetooth.BluetoothManager
import android.bluetooth.BluetoothServerSocket
import android.bluetooth.BluetoothSocket
import android.bluetooth.le.AdvertiseCallback
import android.bluetooth.le.AdvertiseData
import android.bluetooth.le.AdvertiseSettings
import android.bluetooth.le.ScanCallback
import android.bluetooth.le.ScanFilter
import android.bluetooth.le.ScanResult
import android.bluetooth.le.ScanSettings
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import android.os.ParcelFileDescriptor
import android.os.ParcelUuid
import android.os.SystemClock
import android.system.Os
import android.system.OsConstants
import androidx.annotation.RequiresApi
import org.json.JSONObject
import java.io.Closeable
import java.io.FileDescriptor
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.ConcurrentHashMap
import kotlin.concurrent.thread

/**
 * Bluetooth LE: najít zařízení ve vzduchu a dát jádru proud bajtů (kanál L2CAP). Koho hledat a co vysílat, rozhoduje jádro;
 * ověření zařízení i šifrování dělá jádro stejně jako po síti, proto se telefony nemusí párovat v systému.
 */
@RequiresApi(31)
@SuppressLint("MissingPermission") // hlídá povoleno()
class Radio(private val ctx: Context, private val app: mobile.App) {
    private val bt: BluetoothAdapter? = ctx.getSystemService(BluetoothManager::class.java)?.adapter
    private var server: BluetoothServerSocket? = null
    private var vysila = ""
    private var vysilani: AdvertiseCallback? = null
    @Volatile private var chybaVysilani = false
    @Volatile private var obnovVysilani = false
    private var hledani: ScanCallback? = null
    private var hleda = emptySet<String>()
    private var hledaOd = 0L
    private val pokusy = ConcurrentHashMap<String, Long>() // značka → kdy ji smím zkusit znovu
    private val otevrene = ConcurrentHashMap.newKeySet<Closeable>()

    /** Volá služba každé 3 s ze svého vlákna. */
    fun krok() {
        val plan = JSONObject(app.bluetoothPlan())
        val proc = when {
            !povoleno(ctx) -> "nepovoleno"
            bt?.isEnabled != true -> "vypnuto"
            chybaVysilani -> "nevysila"
            else -> ""
        }
        app.bluetoothErr(proc)
        if (proc == "nepovoleno" || proc == "vypnuto") return stop()
        try {
            vysilej(plan.optString("beacon"))
            val s = plan.optJSONArray("seek")
            hledej((0 until (s?.length() ?: 0)).map { s!!.getString(it) }.toSet())
        } catch (e: Exception) { // Bluetooth se vypíná nebo restartuje
            app.log("Bluetooth: ${e.message ?: e.javaClass.simpleName}")
            stop()
        }
    }

    fun stop() {
        runCatching { konecVysilani() }
        runCatching { konecHledani() }
        otevrene.toList().forEach { runCatching { it.close() } }
    }

    // ---- vysílání a příjem ----

    private fun vysilej(znacka: String) {
        if (znacka == vysila && !obnovVysilani) return
        val bylo = vysila == znacka
        if (!bylo || znacka.isEmpty()) konecVysilani() else vysilani?.let { bt!!.bluetoothLeAdvertiser?.stopAdvertising(it) }
        obnovVysilani = false
        if (znacka.isEmpty()) return
        val adv = bt!!.bluetoothLeAdvertiser
        if (adv == null) { chybaVysilani = true; return }
        val s = server ?: bt.listenUsingInsecureL2capChannel().also { server = it; prijimej(it) }
        val data = znacka.chunked(2).map { it.toInt(16).toByte() }.toByteArray() + byteArrayOf((s.psm shr 8).toByte(), s.psm.toByte())
        val cb = object : AdvertiseCallback() {
            override fun onStartSuccess(x: AdvertiseSettings?) { chybaVysilani = false }
            override fun onStartFailure(kod: Int) {
                app.log("Bluetooth: vysílat nejde, kód $kod")
                chybaVysilani = true
            }
        }
        adv.startAdvertising(
            AdvertiseSettings.Builder().setAdvertiseMode(AdvertiseSettings.ADVERTISE_MODE_LOW_POWER)
                .setTxPowerLevel(AdvertiseSettings.ADVERTISE_TX_POWER_MEDIUM).setConnectable(true).build(),
            AdvertiseData.Builder().addServiceData(SLUZBA, data).build(), cb,
        )
        vysilani = cb
        vysila = znacka
    }

    private fun konecVysilani() {
        vysilani?.let { cb -> runCatching { bt?.bluetoothLeAdvertiser?.stopAdvertising(cb) } }
        vysilani = null
        vysila = ""
        chybaVysilani = false
        server?.let { runCatching { it.close() } }
        server = null
    }

    private fun prijimej(s: BluetoothServerSocket) = thread(name = "bt-prijem", isDaemon = true) {
        while (true) {
            val c = try { s.accept() } catch (_: Exception) { break } // zavřeno v konecVysilani
            obnovVysilani = true // po připojení telefon vysílat přestane
            thread(name = "bt-spojeni", isDaemon = true) { predej(c, false) }
        }
    }

    // ---- hledání a volání ----

    private fun hledej(koho: Set<String>) {
        val ted = SystemClock.elapsedRealtime()
        // Dlouhé hledání systém po čase utlumí, proto občas začít znovu.
        if (koho == hleda && (koho.isEmpty() || ted - hledaOd < 5 * 60_000)) return
        konecHledani()
        if (koho.isEmpty()) return
        val sc = bt!!.bluetoothLeScanner ?: return
        val cb = object : ScanCallback() {
            override fun onScanResult(typ: Int, r: ScanResult) = nalezeno(r)
            override fun onScanFailed(kod: Int) = app.log("Bluetooth: hledat nejde, kód $kod")
        }
        val filtry = koho.map { z ->
            val b = z.chunked(2).map { it.toInt(16).toByte() }.toByteArray()
            ScanFilter.Builder().setServiceData(SLUZBA, b, ByteArray(b.size) { -1 }).build()
        }
        sc.startScan(filtry, ScanSettings.Builder().setScanMode(ScanSettings.SCAN_MODE_LOW_POWER).build(), cb)
        hledani = cb
        hleda = koho
        hledaOd = ted
    }

    private fun konecHledani() {
        hledani?.let { cb -> runCatching { bt?.bluetoothLeScanner?.stopScan(cb) } }
        hledani = null
        hleda = emptySet()
    }

    private fun nalezeno(r: ScanResult) {
        val d = r.scanRecord?.getServiceData(SLUZBA) ?: return
        if (d.size != 8) return
        val znacka = d.take(6).joinToString("") { "%02x".format(it) }
        val psm = (d[6].toInt() and 255 shl 8) or (d[7].toInt() and 255)
        val ted = SystemClock.elapsedRealtime()
        if (ted < (pokusy[znacka] ?: 0)) return
        pokusy[znacka] = ted + 60_000
        thread(name = "bt-volani", isDaemon = true) {
            volej(r.device, psm)
            pokusy[znacka] = SystemClock.elapsedRealtime() + 20_000
        }
    }

    private fun volej(d: BluetoothDevice, psm: Int) {
        val s = try { d.createInsecureL2capChannel(psm) } catch (e: Exception) { return app.log("Bluetooth: ${e.message}") }
        try {
            s.connect()
        } catch (e: Exception) {
            runCatching { s.close() }
            return app.log("Bluetooth: zařízení je v dosahu, ale spojit se nejde: ${e.message}")
        }
        predej(s, true)
    }

    // ---- most mezi Bluetooth a jádrem ----

    /** Jádro dostane jeden konec dvojice soketů a přelévá se mezi druhým koncem a Bluetooth. */
    private fun predej(s: BluetoothSocket, volam: Boolean) {
        val a = FileDescriptor()
        val b = FileDescriptor()
        try {
            Os.socketpair(OsConstants.AF_UNIX, OsConstants.SOCK_STREAM, 0, a, b)
            // Malá zásoba: co je v ní, už nejde předběhnout zprávou, že spojení žije.
            for (x in listOf(a, b)) Os.setsockoptInt(x, OsConstants.SOL_SOCKET, OsConstants.SO_SNDBUF, 32 shl 10)
        } catch (e: Exception) {
            runCatching { s.close() }
            return app.log("Bluetooth: ${e.message}")
        }
        val jadro = ParcelFileDescriptor.dup(a)
        Os.close(a)
        val konec = object : Closeable {
            private var hotovo = false

            @Synchronized override fun close() {
                if (hotovo) return
                hotovo = true
                otevrene.remove(this)
                runCatching { s.close() }
                runCatching { Os.shutdown(b, OsConstants.SHUT_RDWR) } // probudí čtení i zápis na obou koncích
            }
        }
        otevrene.add(konec)
        val dovnitr = thread(name = "bt-dovnitr", isDaemon = true) { prelej(s.inputStream, FileOutputStream(b)); konec.close() }
        val ven = thread(name = "bt-ven", isDaemon = true) { prelej(FileInputStream(b), s.outputStream); konec.close() }
        thread(name = "bt-uklid", isDaemon = true) { dovnitr.join(); ven.join(); runCatching { Os.close(b) } }
        val chyba = app.bluetooth(jadro.detachFd(), volam)
        if (chyba.isNotEmpty()) {
            app.log("Bluetooth: $chyba")
            konec.close()
        }
    }

    private fun prelej(z: InputStream, do_: OutputStream) {
        val buf = ByteArray(16 shl 10)
        runCatching {
            while (true) {
                val n = z.read(buf)
                if (n < 0) break
                do_.write(buf, 0, n)
            }
        }
    }

    companion object {
        private val SLUZBA = ParcelUuid.fromString("6f747574-6f6d-4d79-8e63-73796e63426c")
        val PRAVA = if (Build.VERSION.SDK_INT < 31) emptyArray() else
            arrayOf(Manifest.permission.BLUETOOTH_SCAN, Manifest.permission.BLUETOOTH_ADVERTISE, Manifest.permission.BLUETOOTH_CONNECT)

        fun umi(c: Context) = Build.VERSION.SDK_INT >= 31 && c.packageManager.hasSystemFeature(PackageManager.FEATURE_BLUETOOTH_LE)
        fun povoleno(c: Context) = PRAVA.all { c.checkSelfPermission(it) == PackageManager.PERMISSION_GRANTED }
    }
}
