package app.x6.gadget;

import java.io.File;
import java.io.IOException;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.HashSet;
import java.util.List;
import java.util.Set;

/** Bounded external-volume browsing. File contents are read only after selection. */
final class PairingFiles {
    private final List<File> roots = new ArrayList<>();
    PairingFiles(File[] candidates) {
        Set<String> seen = new HashSet<>();
        for (File candidate : candidates) {
            try {
                File root = candidate.getCanonicalFile();
                if (root.isDirectory() && root.canRead() && seen.add(root.getPath())) roots.add(root);
            } catch (IOException | SecurityException ignored) { }
        }
    }
    List<File> roots() { return new ArrayList<>(roots); }
    boolean allowed(File file) {
        try {
            String path = file.getCanonicalPath();
            for (File root : roots) {
                if (path.equals(root.getPath()) || path.startsWith(root.getPath() + File.separator)) return true;
            }
        } catch (IOException | SecurityException ignored) { }
        return false;
    }
    boolean selectable(File file) {
        return allowed(file) && file.isFile() && file.canRead()
                && file.getName().toLowerCase(java.util.Locale.ROOT).endsWith(".json")
                && file.length() > 0 && file.length() <= 65536;
    }
    List<File> children(File directory) {
        List<File> result = new ArrayList<>();
        if (!allowed(directory)) return result;
        File[] children = directory.listFiles();
        if (children == null) return result;
        for (File child : children) {
            if (!child.getName().startsWith(".") && allowed(child)
                    && ((child.isDirectory() && child.canRead()) || selectable(child))) result.add(child);
        }
        Collections.sort(result, new Comparator<File>() {
            @Override public int compare(File a, File b) {
                if (a.isDirectory() != b.isDirectory()) return a.isDirectory() ? -1 : 1;
                return a.getName().compareToIgnoreCase(b.getName());
            }
        });
        return result;
    }
    List<File> findPairing() {
        List<File> found = new ArrayList<>();
        Set<String> visited = new HashSet<>();
        int[] budget = {512};
        for (File root : roots) search(root, 0, budget, visited, found);
        return found;
    }
    private void search(File directory, int depth, int[] budget, Set<String> visited, List<File> found) {
        if (depth > 4 || budget[0] <= 0 || found.size() >= 20) return;
        try { if (!visited.add(directory.getCanonicalPath())) return; }
        catch (IOException ignored) { return; }
        budget[0]--;
        // Check the expected root file first, before entering folders on large USB drives.
        File exact = new File(directory, "x6-pairing.json");
        if (selectable(exact)) found.add(exact);
        for (File child : children(directory)) {
            if (child.isDirectory() && !child.getName().equals("Android"))
                search(child, depth + 1, budget, visited, found);
        }
    }
}
