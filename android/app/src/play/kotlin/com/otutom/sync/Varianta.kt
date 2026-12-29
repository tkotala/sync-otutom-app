package com.otutom.sync

import android.app.Activity
import android.content.Context
import org.json.JSONObject

/** Verze pro Obchod Play: nové verze dodává obchod. */
object Varianta {
    const val OBCHOD = true

    fun instaluj(a: Activity, hlas: (String) -> Unit) = false
}

/** Hlídání přes Shizuku ve verzi z obchodu není; stránka ho při stavu „chybi“ neukáže. */
object Drzeni {
    fun prehled(c: Context): JSONObject = JSONObject().put("stav", "chybi").put("zapnuto", false)
    fun prepni(c: Context, zap: Boolean, hotovo: () -> Unit) = hotovo()
    fun otevri(c: Context) {}
    fun start(c: Context) {}
}
