package com.mediator.backup.core;

import java.nio.charset.StandardCharsets;
import java.util.Locale;
import java.util.regex.Pattern;

/** Turns a phone's folder and file names into ones the server accepts. */
public final class Names {
    private static final Pattern DEVICE = Pattern.compile("(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9]) *(\\..*)?");

    private Names() {
    }

    /** The server path for a file in folder (such as "DCIM/Camera/"). */
    public static String path(String folder, String name) {
        StringBuilder out = new StringBuilder();
        if (folder != null) {
            for (String part : folder.split("/")) {
                if (!part.isEmpty()) out.append(clean(part)).append('/');
            }
        }
        return out.append(clean(name == null ? "" : name)).toString();
    }

    static String clean(String name) {
        StringBuilder b = new StringBuilder();
        for (int i = 0; i < name.length(); i++) {
            char c = name.charAt(i);
            boolean lone = Character.isSurrogate(c) && !(Character.isHighSurrogate(c) && i + 1 < name.length()
                    && Character.isLowSurrogate(name.charAt(i + 1)))
                    && !(Character.isLowSurrogate(c) && i > 0 && Character.isHighSurrogate(name.charAt(i - 1)));
            b.append(c < 0x20 || (c >= 0x7f && c < 0xa0) || "\\/:*?\"<>|".indexOf(c) >= 0 || lone ? '_' : c);
        }
        String s = b.toString();
        // The server limits a name to 255 bytes. Keep the ending: it says the type.
        while (s.getBytes(StandardCharsets.UTF_8).length > 240) {
            int dot = s.lastIndexOf('.');
            int cut = dot > 1 && s.length() - dot < 20 ? dot - 1 : s.length() - 1;
            if (Character.isLowSurrogate(s.charAt(cut))) {
                s = s.substring(0, cut - 1) + s.substring(cut + 1);
            } else {
                s = s.substring(0, cut) + s.substring(cut + 1);
            }
        }
        while (s.endsWith(".") || s.endsWith(" ")) s = s.substring(0, s.length() - 1) + "_";
        if (s.isEmpty()) s = "_";
        if (DEVICE.matcher(s.toUpperCase(Locale.ROOT)).matches()) s = "_" + s;
        return s;
    }
}
