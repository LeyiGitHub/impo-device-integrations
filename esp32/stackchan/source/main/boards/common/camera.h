#ifndef CAMERA_H
#define CAMERA_H

#include <string>

class Camera {
public:
    virtual void SetExplainUrl(const std::string& url, const std::string& token) = 0;
    virtual bool Capture() = 0;
    virtual bool Capture(bool update_preview) {
        (void)update_preview;
        return Capture();
    }
    virtual bool SetHMirror(bool enabled) = 0;
    virtual bool SetVFlip(bool enabled) = 0;
    virtual bool SetSwapBytes(bool enabled) { return false; }  // Optional, default no-op
    virtual std::string Explain(const std::string& question) = 0;
    virtual std::string Explain(const std::string& question, int jpeg_quality) {
        (void)jpeg_quality;
        return Explain(question);
    }
};

#endif // CAMERA_H
