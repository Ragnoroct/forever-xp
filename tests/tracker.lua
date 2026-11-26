local events = {}
local handler
local frame = {}
local trackerPath = arg and arg[1] or "addon/ForeverXPTracker/Tracker.lua"
local trackerDirectory = trackerPath:match("^(.*[/\\])") or ""
local toc = assert(io.open(trackerDirectory .. "ForeverXPTracker.toc", "r"))
local version = assert(toc:read("*a"):match("## Version: (%d+%.%d+%.%d+)"))
toc:close()

function frame:RegisterEvent(event) events[event] = true end
function frame:SetScript(_, callback) handler = callback end
function CreateFrame() return frame end

local level, xp, maxXP, now = 25, 2345, 42000, 1700000000
function UnitFullName() return "Test", "Leaf" end
function UnitLevel() return level end
function UnitXP() return xp end
function UnitXPMax() return maxXP end
function GetServerTime() return now end
GameRulesUtil = { GetEffectiveMaxLevelForPlayer = function() return 60 end }

local function dispatch(event)
    if events[event] then
        handler(frame, event)
    end
end

local function expect(fields, event)
    local expected = "FXP3|" .. fields .. "|54657374204c656166||" .. version .. "|" .. event
    assert(ForeverXPTrackerSnapshot == expected, ForeverXPTrackerSnapshot)
end

dofile(trackerPath)
dispatch("PLAYER_ENTERING_WORLD")
expect("1700000000|25|2345|42000", "PLAYER_ENTERING_WORLD")

level, xp, maxXP, now = 24, 0, 0, 1700000060
dispatch("PLAYER_LOGOUT")
expect("1700000000|25|2345|42000", "PLAYER_ENTERING_WORLD")
dispatch("PLAYER_ENTERING_WORLD")
dispatch("PLAYER_XP_UPDATE")
expect("1700000000|25|2345|42000", "PLAYER_ENTERING_WORLD")

-- A new level with a populated XP maximum is valid before any XP is earned.
level, xp, maxXP, now = 26, 0, 45000, 1700000120
dispatch("PLAYER_LEVEL_UP")
expect("1700000120|26|0|45000", "PLAYER_LEVEL_UP")

level, xp, maxXP, now = 60, 0, 0, 1700000180
dispatch("PLAYER_LEVEL_UP")
expect("1700000180|60|0|0", "PLAYER_LEVEL_UP")

GameRulesUtil.GetEffectiveMaxLevelForPlayer = function() error("level cap unavailable") end
now = now + 1
dispatch("PLAYER_XP_UPDATE")
expect("1700000180|60|0|0", "PLAYER_LEVEL_UP")

-- A new character waits for a complete first reading.
ForeverXPTrackerSnapshot = nil
level = 1
dispatch("PLAYER_ENTERING_WORLD")
assert(ForeverXPTrackerSnapshot == nil)

print("Forever XP capture checks passed")
