package app.x6.gadget;
import java.io.File;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
public final class PairingFilesTest {
    private static void check(boolean ok, String detail) {
        if (!ok) throw new AssertionError(detail);
    }
    public static void main(String[] args) throws Exception {
        Path temp = java.nio.file.Paths.get(args[0]);
        Path mount = Files.createDirectories(temp.resolve("mnt/usb_storage/USB_DISK0/udisk0"));
        Path pairing = Files.write(mount.resolve("x6-pairing.json"), "test-only".getBytes("UTF-8"));
        File[] roots = {temp.resolve("mnt/usb_storage").toFile(), temp.resolve("mnt").toFile()};
        PairingFiles model = new PairingFiles(roots);
        List<File> found = model.findPairing();
        check(found.size() == 1 && found.get(0).getCanonicalFile().equals(pairing.toFile().getCanonicalFile()), "nested USB discovery and deduplication");
        check(model.selectable(pairing.toFile()), "normal JSON");
        File outside = Files.write(temp.resolve("private.json"), "private".getBytes("UTF-8")).toFile();
        check(!model.allowed(outside) && !model.selectable(outside), "outside roots denied");
        check(!model.selectable(mount.resolve("../../../../../private.json").toFile()), "traversal denied");
        Path escape = Files.createSymbolicLink(mount.resolve("escape.json"), outside.toPath());
        check(!model.selectable(escape.toFile()), "outside symlink denied");
        Files.createSymbolicLink(mount.resolve("loop"), temp.resolve("mnt"));
        check(model.findPairing().size() == 1, "symlink loops bounded");
        check(!model.selectable(Files.write(mount.resolve("empty.json"), new byte[0]).toFile()), "empty denied");
        check(!model.selectable(Files.write(mount.resolve("large.json"), new byte[65537]).toFile()), "oversized denied");
        check(!model.selectable(Files.write(mount.resolve("install.apk"), new byte[]{1}).toFile()), "APK excluded");
        check(model.children(temp.toFile()).isEmpty(), "external browsing denied");
        Files.delete(pairing);
        check(model.findPairing().isEmpty(), "removed file not retained");
        check(!model.selectable(pairing.toFile()), "removed selection denied");
        System.out.println("PairingFiles checks passed: nested mounts, boundaries, symlinks, limits, removal");
    }
}
