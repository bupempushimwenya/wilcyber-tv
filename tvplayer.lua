-- tvplayer.lua : makes mpv-android behave like mpv on the computer.
-- Loads the server's matched subtitle, resumes where you left off,
-- and reports your position back to the TV Player server.
local mp = require "mp"

local base, vid = nil, nil
local lastpos, lastdur = 0, 0
local lastsent, counter = 0, 0

-- mpv-android has no curl, so a request is made by asking mpv to "add a subtitle"
-- from the address. The server records the position; mpv ignores the reply.
local function ping(url)
    counter = counter + 1
    mp.command_native_async(
        { name = "sub-add", url = url .. "&n=" .. counter, flags = "auto" },
        function() end)
end

local function report(pos, dur)
    if not vid or not pos or not dur or dur <= 0 then return end
    lastsent = mp.get_time()
    ping(string.format("%s/api/progress-for?path=/api/video/%s/stream&t=%.1f&d=%.1f",
        base, vid, pos, dur))
end

mp.register_event("file-loaded", function()
    local path = mp.get_property("path") or ""
    local b, id = path:match("^(https?://[^/]+)/api/video/(%x+)/stream")
    if not id then base, vid = nil, nil; return end
    base, vid = b, id
    lastpos, lastdur = 0, 0

    local t = tonumber(path:match("[?&]t=([%d%.]+)"))
    if t and t > 5 then
        mp.commandv("seek", tostring(math.max(0, t - 3)), "absolute")
    end
    -- The server's matched subtitle, with your saved delay and speed fix applied.
    mp.commandv("sub-add", b .. "/api/video/" .. id .. "/subtitle.srt", "select", "TV Player", "en")
end)

mp.observe_property("time-pos", "number", function(_, v)
    if not v then return end
    lastpos = v
    lastdur = mp.get_property_number("duration") or lastdur
    if mp.get_time() - lastsent >= 10 then report(lastpos, lastdur) end
end)

-- Pausing (also happens when you leave the app) saves right away.
mp.observe_property("pause", "bool", function(_, paused)
    if paused then report(lastpos, lastdur) end
end)

mp.register_event("seek", function() lastsent = 0 end)

mp.register_event("end-file", function(ev)
    if ev.reason == "eof" then report(lastdur, lastdur) else report(lastpos, lastdur) end
    base, vid = nil, nil
end)
