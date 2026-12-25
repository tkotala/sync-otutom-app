package com.otutom.sync

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.RouteInfo
import android.os.Build
import android.os.Environment
import android.os.ParcelFileDescriptor
import android.os.storage.StorageManager
import org.json.JSONArray
import org.json.JSONObject
import java.net.Inet4Address
import java.net.NetworkInterface
import java.util.concurrent.ConcurrentHashMap

/** Rozhraní a výběr sítě pro jádro. Nerozhoduje podle internetu ani podle toho, zda je síť měřená. */
class Sit(private val ctx: Context, private val zmena: () -> Unit) : mobile.Platform {
    private class Stav(@Volatile var lp: LinkProperties? = null, @Volatile var caps: NetworkCapabilities? = null)

    private val cm = ctx.getSystemService(ConnectivityManager::class.java)
    private val site = ConcurrentHashMap<Network, Stav>()
    private val sledovani = mutableListOf<ConnectivityManager.NetworkCallback>()

    override fun seal(b: ByteArray): ByteArray? = Klice.zabal(b)
    override fun unseal(b: ByteArray): ByteArray? = Klice.rozbal(b)

    /** Vnitřní úložiště, SD karty a USB disky; vypsat si /storage Android aplikaci nedovolí. */
    override fun storages(): String {
        val out = JSONArray()
        for (v in ctx.getSystemService(StorageManager::class.java).storageVolumes.sortedByDescending { it.isPrimary }) {
            val cesta = v.directory?.path ?: continue
            if (v.state == Environment.MEDIA_MOUNTED) out.put(JSONObject().put("path", cesta).put("name", v.getDescription(ctx) ?: ""))
        }
        return out.toString()
    }

    private inner class Hlidac : ConnectivityManager.NetworkCallback() {
        override fun onLinkPropertiesChanged(n: Network, lp: LinkProperties) {
            val s = site.getOrPut(n) { Stav() }
            val stare = s.lp
            s.lp = lp
            if (stare != lp) zmena()
        }

        override fun onCapabilitiesChanged(n: Network, c: NetworkCapabilities) {
            val s = site.getOrPut(n) { Stav() }
            val prvni = s.caps == null
            s.caps = c // síla signálu se mění pořád, to změna sítě není
            if (prvni) zmena()
        }

        override fun onLost(n: Network) {
            if (site.remove(n) != null) zmena()
        }
    }

    fun start() {
        // Wi-Fi i bez internetu: žádost ji drží, i když má telefon mobilní data.
        val wifi = NetworkRequest.Builder().addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
            .removeCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET).build()
        Hlidac().let { cm.requestNetwork(wifi, it); sledovani += it }
        // Všechny ostatní včetně VPN a mobilních dat jen sledovat.
        val vse = NetworkRequest.Builder().clearCapabilities().build()
        Hlidac().let { cm.registerNetworkCallback(vse, it); sledovani += it }
    }

    fun stop() {
        sledovani.forEach { runCatching { cm.unregisterNetworkCallback(it) } }
        sledovani.clear()
        site.clear()
    }

    private fun podle(jmeno: String) = site.entries.firstOrNull { it.value.lp?.interfaceName == jmeno }

    override fun interfaces(): String {
        val out = JSONArray()
        for (ni in NetworkInterface.getNetworkInterfaces()?.toList().orEmpty()) {
            if (runCatching { !ni.isUp || ni.isLoopback }.getOrDefault(true)) continue
            val adresy = JSONArray()
            for (a in ni.interfaceAddresses) {
                val ip = a.address?.hostAddress?.substringBefore('%') ?: continue
                adresy.put("$ip/${a.networkPrefixLength}")
            }
            if (adresy.length() == 0 || ni.name.startsWith("dummy")) continue
            val s = podle(ni.name)?.value
            val vpn = s?.caps?.hasTransport(NetworkCapabilities.TRANSPORT_VPN) ?: TUNEL.containsMatchIn(ni.name)
            val mobil = !vpn && (s?.caps?.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) ?: MOBIL.containsMatchIn(ni.name))
            val o = JSONObject().put("name", ni.name).put("index", ni.index).put("addrs", adresy)
                .put("tunnel", vpn).put("cellular", mobil)
            val trasy = s?.lp?.routes.orEmpty()
            trasy.firstOrNull { it.isDefaultRoute && it.gateway is Inet4Address && !it.gateway!!.isAnyLocalAddress }
                ?.let { o.put("gateway", it.gateway!!.hostAddress) }
            if (vpn) {
                // Neznámé trasy VPN = počítat s tím, že pohltí všechno.
                val r = JSONArray()
                if (s?.lp == null) r.put("0.0.0.0/0").put("::/0")
                else trasy.filter { Build.VERSION.SDK_INT < 33 || it.type == RouteInfo.RTN_UNICAST }.forEach { r.put(it.destination.toString()) }
                o.put("routes", r)
            }
            out.put(o)
        }
        return out.toString()
    }

    /** Vysílaný hotspot mezi sítěmi být nemusí; tam se nepřipíná a rozhoduje trasa v jádře systému. */
    override fun bind(fd: Int, iface: String): String {
        val sit = podle(iface)?.key ?: return ""
        return try {
            ParcelFileDescriptor.fromFd(fd).use { sit.bindSocket(it.fileDescriptor) }
            ""
        } catch (e: Exception) {
            e.message ?: e.javaClass.simpleName
        }
    }

    private companion object {
        val TUNEL = Regex("^(tun|ppp|wg|ipsec|tap)")
        val MOBIL = Regex("^(v4-)?(rmnet|ccmni|pdp|wwan|seth)")
    }
}
