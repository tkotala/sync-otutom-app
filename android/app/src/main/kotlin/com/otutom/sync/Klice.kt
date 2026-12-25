package com.otutom.sync

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Log
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/** Balí klíč k heslům serverů klíčem z Android Keystore, který telefon nikdy neopustí. */
object Klice {
    private const val NAZEV = "hesla"
    private const val SIFRA = "AES/GCM/NoPadding"

    private fun klic(zalozit: Boolean): SecretKey? {
        val u = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (u.getKey(NAZEV, null) as SecretKey?)?.let { return it }
        if (!zalozit) return null
        return KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore").run {
            init(KeyGenParameterSpec.Builder(NAZEV, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM).setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).setKeySize(256).build())
            generateKey()
        }
    }

    fun zabal(b: ByteArray): ByteArray? = zkus {
        val c = Cipher.getInstance(SIFRA).apply { init(Cipher.ENCRYPT_MODE, klic(true)) }
        c.iv + c.doFinal(b) // iv má vždy 12 bajtů
    }

    fun rozbal(b: ByteArray): ByteArray? = zkus {
        val k = klic(false) ?: return@zkus null
        Cipher.getInstance(SIFRA).run { init(Cipher.DECRYPT_MODE, k, GCMParameterSpec(128, b, 0, 12)); doFinal(b, 12, b.size - 12) }
    }

    private fun zkus(f: () -> ByteArray?): ByteArray? = try { f() } catch (e: Exception) { Log.w("SyncOtuTom", "Keystore", e); null }
}
