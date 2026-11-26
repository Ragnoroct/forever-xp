-- Use the version of this Lua file even if WoW has cached older TOC metadata.
local addonVersion = "0.3.5"

local function canRead(value)
    return not issecretvalue or not issecretvalue(value)
end

local function activeRule(name)
    local rule = Enum and Enum.GameRule and Enum.GameRule[name]
    local lookup = C_GameRules and C_GameRules.IsGameRuleActive
    if not rule or not lookup then
        return nil
    end
    local ok, active = pcall(lookup, rule)
    if ok and canRead(active) and type(active) == "boolean" then
        return active
    end
end

local function readRuleset()
    local pvp = activeRule("PvPRuleset")
    local rp = activeRule("RPRuleset")
    local hardcore = activeRule("HardcoreRuleset")
    if hardcore then
        return "HARDCORE"
    end
    if pvp == nil or rp == nil then
        return nil
    end
    if rp then
        return pvp and "RP-PVP" or "RP"
    end
    return pvp and "PVP" or "PVE"
end

local function atLevelCap(level)
    local getCap = GameRulesUtil and GameRulesUtil.GetEffectiveMaxLevelForPlayer
    if not getCap then
        return false
    end
    local ok, cap = pcall(getCap)
    return ok and canRead(cap) and type(cap) == "number" and cap > 0 and level >= cap
end

local ruleset
local function capture(_, event)
    local first, surname = UnitFullName("player")
    local level, xp, maxXP = UnitLevel("player"), UnitXP("player"), UnitXPMax("player")
    if not (canRead(first) and canRead(surname) and canRead(level) and canRead(xp) and canRead(maxXP)) then
        return
    end
    if type(first) ~= "string" or first == "" or type(level) ~= "number" or
        type(xp) ~= "number" or type(maxXP) ~= "number" then
        return
    end
    if level < 1 or xp < 0 or maxXP < 0 or (maxXP > 0 and xp > maxXP) then
        return
    end
    if maxXP == 0 and not atLevelCap(level) then
        return
    end

    local name = first
    if type(surname) == "string" and surname ~= "" and not first:find(" ", 1, true) then
        name = first .. " " .. surname
    end
    -- Encode the name as hex so the saved record needs no Lua string unescaping.
    local hexName = name:gsub(".", function(byte)
        return ("%02x"):format(byte:byte())
    end)
    if not ruleset or event == "PLAYER_ENTERING_WORLD" then
        ruleset = readRuleset() or ruleset
    end
    ForeverXPTrackerSnapshot = ("FXP3|%d|%d|%d|%d|%s|%s|%s|%s"):format(
        GetServerTime(), level, xp, maxXP, hexName, ruleset or "", addonVersion, event)
end

local frame = CreateFrame("Frame")
frame:RegisterEvent("PLAYER_ENTERING_WORLD")
frame:RegisterEvent("PLAYER_XP_UPDATE")
frame:RegisterEvent("PLAYER_LEVEL_UP")
-- WoW writes the last captured values to disk when leaving the character.
frame:SetScript("OnEvent", capture)
