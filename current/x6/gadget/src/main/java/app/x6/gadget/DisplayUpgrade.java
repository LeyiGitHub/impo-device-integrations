package app.x6.gadget;

import android.content.Context;
import org.json.JSONObject;
import java.io.IOException;
import java.nio.charset.StandardCharsets;

/** One-way, local migration. Never reissues tokens or overwrites a rotated pairing. */
final class DisplayUpgrade {
    static boolean ready(Context context) throws Exception {
        return PairingMigration.prepare(context.getFilesDir(), DisplayUpgrade::validate);
    }
    private static void validate(byte[] raw) throws Exception {
        if(raw.length<1||raw.length>65536)throw new IOException("pairing size");
        JSONObject record=new JSONObject(new String(raw,StandardCharsets.UTF_8));
        if(!record.getString("node_id").matches("impo-[0-9a-f-]{36}")
                ||!record.getString("noise_host").equals("gadgets.impo.ai")
                ||!record.getString("api_url_v2").replaceAll("/$", "").equals("https://gadgets.impo.ai")
                ||record.getString("access_token").isEmpty()||record.getString("refresh_token").isEmpty())
            throw new IOException("pairing invalid");
    }
}
